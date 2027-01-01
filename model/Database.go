package model

import (
	"archive/zip"
	"crypto/sha256"
	"database/sql"
	stdErrors "errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/davecgh/go-spew/spew"
	"github.com/pkg/errors"
	"github.com/sergi/go-diff/diffmatchpatch"
	log "github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"

	// Register SQLite driver
	_ "embed"

	_ "github.com/mattn/go-sqlite3"
)

//go:embed data/userData.db
var userDataDatabaseFile []byte

//go:embed data/userData-v2.db
var userDataDatabaseV2 []byte

//go:embed data/default_thumbnail.png
var defaultThumbnailFile []byte

const (
	mediaPrefix              = "independent-media/"
	manifestFilename         = "manifest.json"
	userDataFilename         = "userData.db"
	defaultThumbnailFilename = "default_thumbnail.png"
)

// Database represents the JW Library database as a struct
type Database struct {
	BlockRange                      []*BlockRange
	Bookmark                        []*Bookmark
	IndependentMedia                []*IndependentMedia
	InputField                      []*InputField
	Location                        []*Location
	Note                            []*Note
	PlaylistItem                    []*PlaylistItem
	PlaylistItemIndependentMediaMap []*PlaylistItemIndependentMediaMap
	PlaylistItemLocationMap         []*PlaylistItemLocationMap
	Tag                             []*Tag
	TagMap                          []*TagMap
	UserMark                        []*UserMark

	// BackupV2 selects the schema-16 archive layout with nested media.
	BackupV2          bool
	migrationChecksum string
	// SkipUnsupportedPlaylists allows importing a backup whose playlists use
	// features that cannot be merged yet. Its playlists are left out instead.
	SkipUnsupportedPlaylists bool
	// ContainsUnsupportedPlaylists indicates that the playlists of the
	// imported backup were left out because of SkipUnsupportedPlaylists.
	ContainsUnsupportedPlaylists bool
	// TempDir is used for temporary files. If not set, os.TempDir() will be used.
	TempDir string
	// WorkingDir holds the files of the imported backup or the merged media.
	// Call Close to remove it when the database is no longer needed.
	WorkingDir     string
	ownsWorkingDir bool
}

// FetchFromTable tries to fetch a entry with the given ID. If it can't find it
// or the entry is empty it returns nil.
func (db *Database) FetchFromTable(tableName string, id int) Model {
	if db == nil {
		return nil
	}

	table := reflect.ValueOf(db).Elem().FieldByName(tableName)
	if !table.IsValid() {
		panic(fmt.Sprintf("Table %s does not exist in Database", tableName))
	}

	if id < 0 || id >= table.Len() {
		return nil
	}
	if table.Index(id).IsNil() {
		return nil
	}

	return table.Index(id).Interface().(Model)
}

// PurgeTables removes all entries from the tables mentioned in the tables slice,
// which are named by the fields of the Database slice. If a table doesn't exist,
// an error will be returned.
func (db *Database) PurgeTables(tables []string) error {
	if db == nil {
		return fmt.Errorf("can't purge tables. Database is nil")
	}

	for _, tableName := range tables {
		if tableName == "" {
			continue
		}

		table := reflect.ValueOf(db).Elem().FieldByName(tableName)
		if !table.IsValid() {
			return fmt.Errorf("table %s does not exist in database", tableName)
		}
		table.Set(reflect.MakeSlice(table.Type(), 1, 1))
	}

	return nil
}

// MakeDatabaseCopy creates a deep copy of the given Database, so elements of
// the copy can be safely updated without affecting the original one. The copy
// uses the WorkingDir of the original, so close the original only at the end.
func MakeDatabaseCopy(db *Database) *Database {
	newDB := &Database{migrationChecksum: db.migrationChecksum}

	dbFields := reflect.ValueOf(db).Elem()
	for i := 0; i < dbFields.NumField(); i++ {
		field := dbFields.Field(i)
		if !field.CanInterface() {
			continue
		}

		cpField := reflect.ValueOf(newDB).Elem().Field(i)
		tp := field.Kind()
		switch tp {
		case reflect.Slice:
			cpSlice := reflect.MakeSlice(field.Type(), field.Len(), field.Len())

			for j := 0; j < field.Len(); j++ {
				elem := field.Index(j)

				if elem.IsNil() {
					continue
				}

				switch t := elem.Interface().(type) {
				case Model:
					cpSlice.Index(j).Set(reflect.ValueOf(MakeModelCopy(elem.Interface().(Model))))
				default:
					panic(fmt.Sprintf("Element type %T is not supported for copying", t))
				}
			}
			cpField.Set(cpSlice)
		case reflect.Bool:
			cpField.SetBool(field.Bool())
		case reflect.String:
			cpField.SetString(field.String())
		default:
			panic(fmt.Sprintf("Field type %T is not supported for copying", tp))
		}
	}

	newDB.relinkCopiedPlaylistRelations()
	return newDB
}

// Equals checks if all entries of a Database are equal.
func (db *Database) Equals(other *Database) bool {
	// Make copy of DBs so we can safely transform them if necessary
	dbCp := MakeDatabaseCopy(db)
	otherCp := MakeDatabaseCopy(other)

	// Sort all tables by UniqueKey and update IDs in other tables
	for _, db := range []*Database{dbCp, otherCp} {
		locIDChanges := SortByUniqueKey(&db.Location)
		UpdateIDs(db.Bookmark, "LocationID", locIDChanges)
		UpdateIDs(db.Bookmark, "PublicationLocationID", locIDChanges)
		UpdateIDs(db.InputField, "LocationID", locIDChanges)
		UpdateIDs(db.Note, "LocationID", locIDChanges)
		UpdateIDs(db.TagMap, "LocationID", locIDChanges)
		UpdateIDs(db.UserMark, "LocationID", locIDChanges)
		UpdateIDs(db.PlaylistItemLocationMap, "LocationID", locIDChanges)

		SortByUniqueKey(&db.Bookmark)
		SortByUniqueKey(&db.InputField)

		tagIDChanges := SortByUniqueKey(&db.Tag)
		UpdateIDs(db.TagMap, "TagID", tagIDChanges)

		umIDChanges := SortByUniqueKey(&db.UserMark)
		UpdateIDs(db.BlockRange, "UserMarkID", umIDChanges)
		UpdateIDs(db.Note, "UserMarkID", umIDChanges)

		SortByUniqueKey(&db.BlockRange)

		noteIDChanges := SortByUniqueKey(&db.Note)
		UpdateIDs(db.TagMap, "NoteID", noteIDChanges)

		mediaChanges := SortByUniqueKey(&db.IndependentMedia)
		UpdateIDs(db.PlaylistItemIndependentMediaMap, "IndependentMediaID", mediaChanges)
		itemChanges := SortByUniqueKey(&db.PlaylistItem)
		UpdateIDs(db.TagMap, "PlaylistItemID", itemChanges)
		UpdateIDs(db.PlaylistItemLocationMap, "PlaylistItemID", itemChanges)
		UpdateIDs(db.PlaylistItemIndependentMediaMap, "PlaylistItemID", itemChanges)
		SortByUniqueKey(&db.PlaylistItemLocationMap)
		SortByUniqueKey(&db.PlaylistItemIndependentMediaMap)
		SortByUniqueKey(&db.TagMap)
	}

	// Check if all entries are equal.
	dbFields := reflect.ValueOf(dbCp).Elem()
	otherFields := reflect.ValueOf(otherCp).Elem()
	for i := 0; i < dbFields.NumField(); i++ {
		name := dbFields.Type().Field(i).Name
		if !dbFields.Field(i).CanInterface() || name == "TempDir" || name == "WorkingDir" || name == "SkipUnsupportedPlaylists" || name == "ContainsUnsupportedPlaylists" {
			continue
		}
		dbField := dbFields.Field(i)
		otherField := otherFields.Field(i)

		tp := dbField.Kind()
		switch tp {
		case reflect.Slice:
			if !dbField.CanInterface() || !otherField.CanInterface() {
				continue
			}

			populated := func(v reflect.Value) bool {
				for j := 0; j < v.Len(); j++ {
					if !v.Index(j).IsNil() {
						return true
					}
				}
				return false
			}
			if !populated(dbField) && !populated(otherField) {
				continue
			}
			if dbField.Len() != otherField.Len() {
				fmt.Printf("Length of slices at index %d are not equal: %d vs %d\n", i, dbField.Len(), otherField.Len())
				return false
			}

			for j := 0; j < dbField.Len(); j++ {
				dElem := dbField.Index(j)
				oElem := otherField.Index(j)

				if dElem.IsNil() {
					if oElem.IsNil() {
						continue
					} else {
						return false
					}
				}

				if !dElem.MethodByName("Equals").Call([]reflect.Value{oElem})[0].Bool() {
					fmt.Println("Found different entries: ")
					left := spew.Sdump(dElem.Interface())
					right := spew.Sdump(oElem.Interface())
					fmt.Printf("%s \nvs\n %s", left, right)
					dmp := diffmatchpatch.New()
					diffs := dmp.DiffMain(left, right, true)
					fmt.Println("Diff:")
					fmt.Println(dmp.DiffPrettyText(diffs))
					return false
				}
			}
		case reflect.Bool:
			if dbFields.Field(i).Bool() != otherFields.Field(i).Bool() {
				return false
			}
		case reflect.String:
			if dbFields.Field(i).String() != otherFields.Field(i).String() {
				return false
			}
		default:
			panic(fmt.Sprintf("field type %T is not supported for checking equality", tp))
		}
	}

	return true
}

// CreateWorkingDirectory gives the database a new directory for its files.
// The previous directory is removed first.
func (db *Database) CreateWorkingDirectory() error {
	dir, err := os.MkdirTemp(db.TempDir, "library-merger")
	if err != nil {
		return err
	}
	if err := db.Close(); err != nil {
		return stdErrors.Join(err, os.RemoveAll(dir))
	}
	db.WorkingDir, db.ownsWorkingDir = dir, true
	return nil
}

// Close removes the working directory if this database created it. Copies
// share the directory of the original but never remove it.
func (db *Database) Close() error {
	if db == nil || !db.ownsWorkingDir {
		return nil
	}
	if err := os.RemoveAll(db.WorkingDir); err != nil {
		return err
	}
	db.WorkingDir, db.ownsWorkingDir = "", false
	return nil
}

// ImportJWLBackup unzips a given JW Library Backup file and imports the
// included SQLite DB to the Database struct
func (db *Database) ImportJWLBackup(filename string) error {
	// Import into a new Database, so a failed import keeps the previous one.
	imported := &Database{TempDir: db.TempDir, SkipUnsupportedPlaylists: db.SkipUnsupportedPlaylists}
	if err := imported.importJWLBackup(filename); err != nil {
		return stdErrors.Join(err, imported.Close())
	}
	if err := db.Close(); err != nil {
		return stdErrors.Join(err, imported.Close())
	}
	*db = *imported
	return nil
}

func (db *Database) importJWLBackup(filename string) error {
	if err := db.CreateWorkingDirectory(); err != nil {
		return errors.Wrap(err, "Error while creating temporary directory")
	}
	tmp := db.WorkingDir

	r, err := zip.OpenReader(filename)
	if err != nil {
		return err
	}
	defer r.Close()

	nestedMedia := false
	for _, file := range r.File {
		if strings.HasPrefix(file.Name, mediaPrefix) {
			nestedMedia = true
		}
		if file.Name == mediaPrefix {
			continue
		}
		name := strings.TrimPrefix(file.Name, mediaPrefix)
		if file.Name != name && reservedFilename(name) {
			return fmt.Errorf("invalid backup filename %q", file.Name)
		}
		// Keep a flat working directory for media from both archive versions.
		// Make sure a backup cannot write outside the directory.
		if err := validateBackupFilename(name); err != nil {
			return err
		}
		fileReader, err := file.Open()
		if err != nil {
			return fmt.Errorf("failed to open file: %w", err)
		}
		path := filepath.Join(tmp, name)
		targetFile, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return stdErrors.Join(fmt.Errorf("failed to open target file: %w", err), fileReader.Close())
		}
		_, copyErr := io.Copy(targetFile, fileReader)
		readErr, closeErr := fileReader.Close(), targetFile.Close()
		if copyErr != nil {
			return errors.Wrap(copyErr, "Error while copying files from backup to temporary folder")
		}
		if err := stdErrors.Join(readErr, closeErr); err != nil {
			return errors.Wrap(err, "Error while copying files from backup to temporary folder")
		}
	}

	// Import manifest
	path := filepath.Join(tmp, manifestFilename)
	manifest := manifest{}
	if err := manifest.importManifest(path); err != nil {
		return errors.Wrap(err, "Error while importing manifest")
	}

	// Make sure that we support this backup version
	if err := manifest.validateManifest(); err != nil {
		return fmt.Errorf("backup incompatible: %w", err)
	}

	db.BackupV2 = manifest.Version == manifestV2
	if nestedMedia && !db.BackupV2 {
		return fmt.Errorf("unexpected media directory in version 1 backup")
	}
	// Fill the Database with actual data
	if err := validateBackupFilename(manifest.UserDataBackup.DatabaseName); err != nil {
		return err
	}
	path = filepath.Join(tmp, manifest.UserDataBackup.DatabaseName)
	if err = db.importSQLite(path); err != nil {
		return fmt.Errorf("importSQLite: %w", err)
	}
	if db.BackupV2 {
		for _, loc := range db.Location {
			if loc != nil {
				loc.useV2Key = true
			}
		}
		for _, media := range db.IndependentMedia {
			if media != nil {
				media.FilePath = strings.TrimPrefix(media.FilePath, mediaPrefix)
				if reservedFilename(media.FilePath) {
					return fmt.Errorf("invalid independent media path %q", media.FilePath)
				}
			}
		}
		for _, item := range db.PlaylistItem {
			if item != nil {
				item.ThumbnailFilePath.String = strings.TrimPrefix(item.ThumbnailFilePath.String, mediaPrefix)
			}
		}
	}
	if err = validateIndependentMedia(tmp, db.IndependentMedia); err != nil {
		return fmt.Errorf("validateIndependentMedia: %w", err)
	}
	// Link after validation: two hash formats of the same file then have the
	// same media key, which the repeat numbers depend on.
	return db.LinkPlaylistItems()
}

// importSQLite imports a given SQLite DB into the Database struct
func (db *Database) importSQLite(filename string) error {
	// Open SQLite file as immutable to avoid locks (and therefore speed up import)
	sqlite, err := sql.Open("sqlite3", filename+"?immutable=1")
	if err != nil {
		return errors.Wrap(err, "Error while opening SQLite database")
	}
	defer sqlite.Close()

	// SQLx validates the migration checksum against the installed app.
	// Carry it through locally from the v2 input that supplies the format.
	if db.BackupV2 {
		var migrations int
		if err := sqlite.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='_sqlx_migrations'").Scan(&migrations); err != nil {
			return err
		}
		if migrations != 0 {
			err := sqlite.QueryRow("SELECT checksum FROM _sqlx_migrations WHERE version=16 AND success=1 AND length(checksum)=48").Scan(&db.migrationChecksum)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
		}
	}

	var group errgroup.Group
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &BlockRange{})
		if err != nil {
			return err
		}
		db.BlockRange = BlockRange{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &Bookmark{})
		if err != nil {
			return err
		}
		db.Bookmark = Bookmark{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &InputField{})
		if err != nil {
			return err
		}
		db.InputField = InputField{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &Location{})
		if err != nil {
			return err
		}
		db.Location = Location{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &Note{})
		if err != nil {
			return err
		}
		db.Note = Note{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &Tag{})
		if err != nil {
			return err
		}
		db.Tag = Tag{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &TagMap{})
		if err != nil {
			return err
		}
		db.TagMap = TagMap{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &UserMark{})
		if err != nil {
			return err
		}
		db.UserMark = UserMark{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &IndependentMedia{})
		if err != nil {
			return err
		}
		db.IndependentMedia = IndependentMedia{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &PlaylistItem{})
		if err != nil {
			return err
		}
		db.PlaylistItem = PlaylistItem{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &PlaylistItemIndependentMediaMap{})
		if err != nil {
			return err
		}
		db.PlaylistItemIndependentMediaMap = PlaylistItemIndependentMediaMap{}.MakeSlice(mdl)
		return nil
	})
	group.Go(func() error {
		mdl, err := fetchFromSQLite(sqlite, &PlaylistItemLocationMap{})
		if err != nil {
			return err
		}
		db.PlaylistItemLocationMap = PlaylistItemLocationMap{}.MakeSlice(mdl)
		return nil
	})
	if err := group.Wait(); err != nil {
		return err
	}

	// We have not seen markers in real backups yet, so we do not know how to
	// merge them. Rather than risk breaking the playlists, they are left out
	// only if the caller allows it.
	for _, table := range []string{"PlaylistItemMarker", "PlaylistItemMarkerBibleVerseMap", "PlaylistItemMarkerParagraphMap"} {
		count, err := getTableEntryCount(sqlite, table)
		if err != nil {
			return err
		}
		if count == 0 {
			continue
		}
		if !db.SkipUnsupportedPlaylists {
			return fmt.Errorf("merging of playlists is not supported yet for table %s; use SkipUnsupportedPlaylists to leave out the playlists of this backup", table)
		}
		db.ContainsUnsupportedPlaylists = true
		db.removePlaylists()
		break
	}

	return nil
}

// fetchFromSQLite fetches the entries for a given modelType and returns a slice
// of entries, for which the index corresponds to the ID in the SQLite DB
func fetchFromSQLite(sqlite *sql.DB, modelType Model) ([]Model, error) {
	// Create slice of correct size (number of entries)
	capacity, err := getSliceCapacity(sqlite, modelType)
	if err != nil {
		return nil, errors.Wrap(err, "Could not determine number of entries in SQLite database")
	}
	result := make([]Model, capacity)

	rows, err := sqlite.Query(fmt.Sprintf("SELECT * FROM %s", modelType.tableName()))
	if err != nil {
		return nil, errors.Wrap(err, "Error while querying SQLite database")
	}

	// Put entries in slice with the index coresponding to the ID in the SQLite DB
	i := 1
	defer rows.Close()
	for rows.Next() {
		var m Model
		switch tp := modelType.(type) {
		case *BlockRange:
			m = &BlockRange{}
		case *Bookmark:
			m = &Bookmark{}
		case *IndependentMedia:
			m = &IndependentMedia{}
		case *InputField:
			m = &InputField{pseudoID: i}
		case *Location:
			m = &Location{}
		case *Note:
			m = &Note{}
		case *PlaylistItem:
			m = &PlaylistItem{}
		case *PlaylistItemIndependentMediaMap:
			m = &PlaylistItemIndependentMediaMap{pseudoID: i}
		case *PlaylistItemLocationMap:
			m = &PlaylistItemLocationMap{pseudoID: i}
		case *Tag:
			m = &Tag{}
		case *TagMap:
			m = &TagMap{}
		case *UserMark:
			m = &UserMark{}
		default:
			panic(fmt.Sprintf("Fetching %T is not supported!", tp))
		}
		mn, err := m.scanRow(rows)
		if err != nil {
			// For some reason a row might contain NULL entries, even though the schema
			// shouldn't allow this. Instead of failing the whole import, we can simply skip
			// this entry as the data anyway wouldn't be valid.
			if !isNullableMismatch(err, rows) {
				return nil, errors.Wrapf(err, "Error while scanning row for %T", modelType)
			}
			fmt.Println(err)
			log.Warnf("Nullable mismatch in %T at index %d detected. Skipping entry", m, i)
			i++
			continue
		}
		if mn.ID() < 0 || mn.ID() >= len(result) {
			return nil, fmt.Errorf("invalid ID %d in table %s", mn.ID(), modelType.tableName())
		}
		result[mn.ID()] = mn
		i++
	}
	err = rows.Err()
	if err != nil {
		return nil, errors.Wrapf(err, "Error while scanning results for %T from SQLite database", modelType)
	}

	return result, nil
}

// isNullableMismatch checks if a given error is due to a NULL entry in a column that only allows
// non-NULL entries. If this is the case and no other schema mismatch is detected, true is returned.
func isNullableMismatch(err error, rows *sql.Rows) bool {
	if err == nil || rows == nil {
		return false
	}

	re := regexp.MustCompile(`Scan error on column index (\d+), name "(\w+)": converting NULL to (\w+) is unsupported`)
	matches := re.FindStringSubmatch(err.Error())
	if len(matches) != 4 {
		return false
	}

	index, err := strconv.ParseInt(matches[1], 0, 64)
	if err != nil {
		return false
	}

	ct, err := rows.ColumnTypes()
	if err != nil {
		return false
	}

	if len(ct) <= int(index) {
		return false
	}

	column := ct[index]
	if column == nil {
		return false
	}

	if column.Name() != matches[2] {
		return false
	}

	if typeName, ok := dbTypeToGoType[column.DatabaseTypeName()]; !ok || typeName != matches[3] {
		return false
	}

	if n, _ := column.Nullable(); n {
		return false
	}

	return true
}

// getTableEntryCount returns the number of entries in a given table
func getTableEntryCount(sqlite *sql.DB, tableName string) (int, error) {
	var count int
	err := sqlite.QueryRow(fmt.Sprintf("SELECT Count(*) FROM %s", tableName)).Scan(&count)
	if err != nil {
		return 0, errors.Wrapf(err, "Error while determing entry count of table %s", tableName)
	}

	return count, nil
}

const maxID = 10_000_000

// getSliceCapacity determines the needed capacity for a slice from a table
// by looking at the highest ID in the DB. If the table does not have a ID
// column, it will simply count the number of entries.
func getSliceCapacity(sqlite *sql.DB, modelType Model) (int, error) {
	var query string
	if modelType.idName() != "" {
		query = fmt.Sprintf("SELECT %s FROM %s ORDER BY %s DESC LIMIT 1",
			modelType.idName(), modelType.tableName(), modelType.idName())
	} else {
		query = fmt.Sprintf("SELECT COUNT(*) FROM %s", modelType.tableName())
	}
	row, err := sqlite.Query(query)
	if err != nil {
		return 0, err
	}
	defer row.Close()

	capacity := 0
	for row.Next() {
		if err := row.Scan(&capacity); err != nil {
			return 0, err
		}
	}

	// The slice is indexed by ID, so a single corrupt row with a huge ID would
	// otherwise allocate gigabytes and crash the app.
	if capacity < 0 || capacity >= maxID {
		return 0, fmt.Errorf("ID %d in table %s is out of the supported range", capacity, modelType.tableName())
	}

	// Index in DB starts with 1, so 0 is always nil
	return capacity + 1, nil
}

// validateIndependentMedia checks payload bytes in the retained import directory.
func validateIndependentMedia(dir string, independentMedia []*IndependentMedia) error {
	for _, im := range independentMedia {
		if im == nil {
			continue
		}
		if err := validateBackupFilename(im.FilePath); err != nil {
			return fmt.Errorf("invalid independent media path %q: %w", im.FilePath, err)
		}
		file, err := os.Open(filepath.Join(dir, im.FilePath))
		if stdErrors.Is(err, fs.ErrNotExist) {
			// JW Library sometimes leaves the file out of the backup. Keep the
			// row, so the playlist stays as JW Library wrote it.
			im.fileMissing = true
			continue
		}
		if err != nil {
			return err
		}
		hasher := sha256.New()
		_, copyErr := io.Copy(hasher, file)
		closeErr := file.Close()
		if err := stdErrors.Join(copyErr, closeErr); err != nil {
			return err
		}
		digest := hasher.Sum(nil)
		canonical := fmt.Sprintf("%x", digest)
		if !strings.EqualFold(im.Hash, canonical) && !strings.EqualFold(im.Hash, nativeHash(digest)) {
			return fmt.Errorf("independent media hash mismatch for %q", im.FilePath)
		}
		im.contentHash = canonical
	}

	return nil
}

func reservedFilename(name string) bool {
	return strings.EqualFold(name, manifestFilename) || strings.EqualFold(name, userDataFilename) || strings.EqualFold(name, defaultThumbnailFilename)
}

// validateBackupFilename rejects names that are not a plain file in the backup.
func validateBackupFilename(name string) error {
	if name == "." || name == ".." || !filepath.IsLocal(name) || strings.ContainsAny(name, "/\\") {
		return fmt.Errorf("invalid backup filename %q", name)
	}
	return nil
}

// ExportJWLBackup creates a .jwlibrary backup file out of a Database{} struct
func (db *Database) ExportJWLBackup(filename string) error {
	// Create tmp folder and place all files there
	tmp, err := os.MkdirTemp(db.TempDir, "library-merger")
	if err != nil {
		return errors.Wrap(err, "Error while creating temporary directory")
	}
	defer os.RemoveAll(tmp)

	// Create userData.db
	dbPath := filepath.Join(tmp, userDataFilename)
	if err := db.saveToNewSQLite(dbPath); err != nil {
		return errors.Wrap(err, "Could not create SQLite database for exporting")
	}

	// Create manifest.json
	manifestPath := filepath.Join(tmp, manifestFilename)
	mfst, err := generateManifest("library-merger", dbPath)
	if err != nil {
		return errors.Wrap(err, "Error while generating manifest")
	}
	if db.BackupV2 {
		mfst.Version = manifestV2
		mfst.CreationDate = time.Now().UTC().Format(time.RFC3339)
		mfst.UserDataBackup.LastModifiedDate = mfst.CreationDate
	}
	if err := mfst.exportManifest(manifestPath); err != nil {
		return errors.Wrap(err, "Error while creating manifest.json")
	}

	defaultThumbnailPath := filepath.Join(tmp, defaultThumbnailFilename)
	if err := os.WriteFile(defaultThumbnailPath, defaultThumbnailFile, 0o644); err != nil {
		return fmt.Errorf("writing default thumbnail to %s: %w", defaultThumbnailPath, err)
	}

	// Store files in .jwlibrary (zip)-file
	files := []zipEntry{{dbPath, userDataFilename}, {manifestPath, manifestFilename}, {defaultThumbnailPath, defaultThumbnailFilename}}
	included := map[string]bool{defaultThumbnailFilename: true}
	for _, im := range db.IndependentMedia {
		if im == nil {
			continue
		}
		if reservedFilename(im.FilePath) {
			return fmt.Errorf("reserved media filename %q", im.FilePath)
		}
		if err := validateBackupFilename(im.FilePath); err != nil {
			return err
		}
		included[im.FilePath] = true
		if !im.FileMissing() {
			name := im.FilePath
			if db.BackupV2 {
				name = mediaPrefix + name
			}
			files = append(files, zipEntry{filepath.Join(db.WorkingDir, im.FilePath), name})
		}
	}
	for _, item := range db.PlaylistItem {
		if item != nil && item.ThumbnailFilePath.Valid && item.ThumbnailFilePath.String != "" && !included[item.ThumbnailFilePath.String] {
			return fmt.Errorf("missing playlist thumbnail %q", item.ThumbnailFilePath.String)
		}
	}
	if err := zipFiles(filename, files); err != nil {
		return errors.Wrap(err, fmt.Sprintf("Error while storing files in zip archive %s", filename))
	}

	return nil
}

// saveToNewSQLite creates a new SQLite database with the JW Library scheme
// and saves all entries of the Database{} struct to it
func (db *Database) saveToNewSQLite(filename string) error {
	if err := createEmptySQLiteDB(filename, db.BackupV2); err != nil {
		return errors.Wrap(err, "Error while creating new empty SQLite database")
	}

	sqlite, err := sql.Open("sqlite3", filename)
	if err != nil {
		return errors.Wrap(err, "Error while opening SQLite database")
	}
	defer sqlite.Close()

	// For every field of the Database{} struct, create a []model slice
	// and use it to insert its entries to the new SQLite DB
	dbFields := reflect.ValueOf(db).Elem()
	for j := 0; j < dbFields.NumField(); j++ {
		if dbFields.Field(j).Kind() != reflect.Slice {
			continue
		}
		slice := dbFields.Field(j).Interface()
		mdl, err := MakeModelSlice(slice)
		if err != nil {
			return err
		}
		if db.BackupV2 {
			prepareV2Rows(mdl)
		}
		if err := insertEntries(sqlite, mdl); err != nil {
			return errors.Wrapf(err, "Error while inserting entries of field %d", j)
		}
	}

	if db.BackupV2 {
		if db.migrationChecksum != "" {
			if _, err := sqlite.Exec("INSERT INTO _sqlx_migrations(version,description,success,checksum,execution_time) VALUES(16,'initial schema',1,?,0)", []byte(db.migrationChecksum)); err != nil {
				return err
			}
		}
		if _, err := sqlite.Exec("UPDATE LastModified SET LastModified = strftime('%Y-%m-%dT%H:%M:%SZ','now')"); err != nil {
			return err
		}
	}
	// Vacuum to clean up SQLite DB
	_, err = sqlite.Exec("VACUUM")
	if err != nil {
		return errors.Wrap(err, "Error while vacuuming SQLite DB")
	}

	return nil
}

// insertEntries INSERTs entries of []model into a given SQLite database.
// It does it by dynamically parsing all fields of a struct implementing
// model using reflection and creating a query for SQLite out of it.
func insertEntries(sqlite *sql.DB, m []Model) error {
	if len(m) == 0 {
		return nil
	}

	// Figure out tableName and rowCount. As we don't know for sure,
	// which entry will be nil-pointer, we just try until we find a non-empty
	// one and call the functions there.
	tableName := ""
	rowCount := 0
	foundEntry := false
	for _, mdl := range m {
		if reflect.ValueOf(mdl).Elem().IsValid() {
			tableName = mdl.tableName()
			foundEntry = true

			// Count number of fields that don't have the "ignore" tag set
			reflTypes := reflect.TypeOf(mdl).Elem()
			for j := 0; j < reflTypes.NumField(); j++ {
				if _, ignore := reflTypes.Field(j).Tag.Lookup("ignore"); ignore {
					continue
				}
				rowCount++
			}
			break
		}
	}
	// If slice is empty, we don't need to continue
	if !foundEntry {
		return nil
	}

	tx, err := sqlite.Begin()
	if err != nil {
		return err
	}

	// Dynamically add all column-names of the struct to the query
	query := fmt.Sprintf("INSERT INTO %s VALUES (", tableName)
	for i := 0; i < rowCount; i++ {
		query += "?"
		if i+1 < rowCount {
			query += ", "
		}
	}
	query += ")"

	stmt, err := tx.Prepare(query)
	if err != nil {
		return errors.Wrapf(err, "Error while preparing query %s", query)
	}
	defer stmt.Close()

	for _, entry := range m {
		// Prepare struct for ingestion with stmt.Exec
		values := make([]interface{}, rowCount)
		reflValues := reflect.ValueOf(entry).Elem()
		reflTypes := reflect.TypeOf(entry).Elem()

		// Check if entry is actually a nil-pointer and shouldn't be considered
		if !reflValues.IsValid() {
			continue
		}

		// Add all fields of the struct to the values slice, so we can ingest them later
		for j := 0; j < reflValues.NumField(); j++ {
			// If struct field has `ignore` tag then skip it
			if _, ignore := reflTypes.Field(j).Tag.Lookup("ignore"); ignore {
				continue
			}
			v := reflValues.Field(j).Interface()
			values[j] = v
		}

		if _, err := stmt.Exec(values...); err != nil {
			return errors.Wrap(err, fmt.Sprintf("Could not insert entry %v", entry))
		}
	}

	if err := tx.Commit(); err != nil {
		return errors.Wrap(err, "Error while commiting entries")
	}

	return nil
}

// createEmptySQLiteDB creates a new SQLite database at filename with the base userData.db from JWLibrary
func createEmptySQLiteDB(filename string, v2 bool) error {
	template := userDataDatabaseFile
	if v2 {
		template = userDataDatabaseV2
	}
	if err := os.WriteFile(filename, template, 0600); err != nil {
		return errors.Wrap(err, fmt.Sprintf("Error while saving new SQLite database at %s", filename))
	}

	return nil
}

// maps a DatabaseTypeName to a go type name
var dbTypeToGoType = map[string]string{
	"INTEGER": "int",
	"TEXT":    "string",
}

// Transform copies so previewing thumbnails and exporting again use the
// original working directory and filenames.
func prepareV2Rows(rows []Model) {
	for i, row := range rows {
		switch value := row.(type) {
		case *IndependentMedia:
			if value != nil {
				media := *value
				media.FilePath = mediaPrefix + media.FilePath
				rows[i] = &media
			}
		case *PlaylistItem:
			if value != nil && value.ThumbnailFilePath.Valid {
				item := *value
				item.ThumbnailFilePath.String = mediaPrefix + item.ThumbnailFilePath.String
				rows[i] = &item
			}
		case *Note:
			if value != nil {
				note := *value
				note.Created = v2Date(note.Created)
				note.LastModified = v2Date(note.LastModified)
				rows[i] = &note
			}
		}
	}
}

// SameBackupFormat checks the migration as well as the archive version.
// Two missing checksums match, but a missing checksum cannot match a known one.
func (db *Database) SameBackupFormat(other *Database) bool {
	return db.BackupV2 == other.BackupV2 && db.migrationChecksum == other.migrationChecksum
}

// InheritBackupFormat copies the common format after the compatibility check.
func (db *Database) InheritBackupFormat(source *Database) {
	db.BackupV2 = source.BackupV2
	db.migrationChecksum = source.migrationChecksum
}
