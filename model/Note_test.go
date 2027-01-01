package model

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"text/tabwriter"

	"github.com/stretchr/testify/assert"
)

func TestNote_SetID(t *testing.T) {
	m1 := &Note{NoteID: 1}
	m1.SetID(10)
	assert.Equal(t, 10, m1.NoteID)

	m2 := Note{NoteID: 2}
	m2.SetID(20)
	assert.Equal(t, 20, m2.NoteID)
}

func TestNote_UniqueKey(t *testing.T) {
	m := &Note{NoteID: 1, GUID: "A GUID"}
	assert.Equal(t, "A GUID", m.UniqueKey())
}

func TestNote_Equals(t *testing.T) {
	m1 := &Note{
		NoteID:          1,
		GUID:            "GUIDFOR1",
		UserMarkID:      sql.NullInt32{Int32: 1, Valid: true},
		LocationID:      sql.NullInt32{Int32: 1, Valid: true},
		Title:           sql.NullString{String: "A Title", Valid: true},
		Content:         sql.NullString{String: "The content", Valid: true},
		LastModified:    "2017-06-01T19:36:28+0200",
		Created:         "2017-06-01T19:36:28+0200",
		BlockType:       0,
		BlockIdentifier: sql.NullInt32{},
	}
	m1_1 := &Note{
		NoteID:          2,
		GUID:            "GUIDFOR1",
		UserMarkID:      sql.NullInt32{Int32: 1, Valid: true},
		LocationID:      sql.NullInt32{Int32: 1, Valid: true},
		Title:           sql.NullString{String: "A Title", Valid: true},
		Content:         sql.NullString{String: "The content", Valid: true},
		LastModified:    "2017-06-01T19:36:28+0200",
		Created:         "2017-06-01T19:36:27+0200",
		BlockType:       0,
		BlockIdentifier: sql.NullInt32{},
	}
	m2 := &Note{
		NoteID:          3,
		GUID:            "GUIDFOR3",
		UserMarkID:      sql.NullInt32{Int32: 1, Valid: true},
		LocationID:      sql.NullInt32{Int32: 1, Valid: true},
		Title:           sql.NullString{String: "A early Title", Valid: true},
		Content:         sql.NullString{String: "The early content", Valid: true},
		LastModified:    "2017-06-01T19:36:28+0200",
		Created:         "2017-06-01T19:36:28+0200",
		BlockType:       0,
		BlockIdentifier: sql.NullInt32{},
	}
	m2_1 := &Note{
		NoteID:          3,
		GUID:            "GUIDFOR3",
		UserMarkID:      sql.NullInt32{Int32: 1, Valid: true},
		LocationID:      sql.NullInt32{Int32: 1, Valid: true},
		Title:           sql.NullString{String: "A early Title", Valid: true},
		Content:         sql.NullString{String: "The early content", Valid: true},
		LastModified:    "2020-06-01T19:36:28+0200",
		Created:         "2017-06-01T19:36:28+0200",
		BlockType:       0,
		BlockIdentifier: sql.NullInt32{},
	}
	assert.True(t, m1.Equals(m1_1))
	assert.False(t, m1.Equals(m2))
	assert.True(t, m2.Equals(m2_1))
}

func TestNote_RelatedEntries(t *testing.T) {
	db := &Database{
		Location: []*Location{
			nil,
			{
				LocationID: 1,
				Title:      sql.NullString{"Location-Title", true},
			},
		},
		Note: []*Note{
			nil,
			{
				NoteID:          1,
				GUID:            "GUIDFOR1",
				UserMarkID:      sql.NullInt32{Int32: 1, Valid: true},
				LocationID:      sql.NullInt32{Int32: 1, Valid: true},
				Title:           sql.NullString{String: "A Title", Valid: true},
				Content:         sql.NullString{String: "Content", Valid: true},
				LastModified:    "2017-06-01T19:36:28+0200",
				Created:         "2017-06-01T19:36:28+0200",
				BlockType:       0,
				BlockIdentifier: sql.NullInt32{},
			},
		},
		UserMark: []*UserMark{
			nil,
			{
				UserMarkID: 1,
				ColorIndex: 5,
			},
		},
	}

	assert.Equal(t, Related{}, db.Note[1].RelatedEntries(nil))
	assert.Equal(t, Related{Location: db.Location[1], UserMark: db.UserMark[1]}, db.Note[1].RelatedEntries(db))
}

func TestNote_PrettyPrint(t *testing.T) {
	m1 := &Note{
		NoteID:          1,
		GUID:            "GUIDFOR1",
		UserMarkID:      sql.NullInt32{Int32: 1, Valid: true},
		LocationID:      sql.NullInt32{Int32: 1, Valid: true},
		Title:           sql.NullString{String: "A Title", Valid: true},
		Content:         sql.NullString{String: "A very long content string that should hopefully result in a line break after max. 80 characters...", Valid: true},
		LastModified:    "2017-06-01T19:36:28+0200",
		Created:         "2017-06-01T19:36:28+0200",
		BlockType:       0,
		BlockIdentifier: sql.NullInt32{},
	}

	buf := new(bytes.Buffer)
	w := tabwriter.NewWriter(buf, 0, 0, 1, ' ', 0)
	fmt.Fprint(w, "\nTitle:\tA Title")
	fmt.Fprint(w, "\nContent:\tA very long content string that should hopefully result in a line\n\tbreak after max. 80 characters...")
	fmt.Fprint(w, "\nLastModified:\t2017-06-01T19:36:28+0200")
	fmt.Fprint(w, "\nCreated:\t2017-06-01T19:36:28+0200")
	w.Flush()
	expectedResult := buf.String()

	assert.Equal(t, expectedResult, m1.PrettyPrint(nil))

	db := &Database{
		Location: []*Location{
			nil,
			{
				LocationID:   1,
				Title:        sql.NullString{"Location-Title", true},
				MepsLanguage: sql.NullInt32{Int32: 0, Valid: true},
			},
		},
		UserMark: []*UserMark{
			nil,
			{
				UserMarkID: 1,
				ColorIndex: 5,
			},
		},
	}

	buf.Reset()
	fmt.Fprint(w, "\nTitle:\tA Title")
	fmt.Fprint(w, "\nContent:\tA very long content string that should hopefully result in a line\n\tbreak after max. 80 characters...")
	fmt.Fprint(w, "\nLastModified:\t2017-06-01T19:36:28+0200")
	fmt.Fprint(w, "\nCreated:\t2017-06-01T19:36:28+0200")
	fmt.Fprint(w, "\n\n\nRelated Location:\n\nTitle:\tLocation-Title\nIssueTagNumber:\t0\nMepsLanguage:\t0")
	fmt.Fprint(w, "\n\n\nRelated UserMark:\n\nColorIndex:\t5")
	w.Flush()
	expectedResult = buf.String()

	assert.Equal(t, expectedResult, m1.PrettyPrint(db))
}

func TestNote_MarshalJSON(t *testing.T) {
	m1 := &Note{
		NoteID:          1,
		GUID:            "GUIDFOR1",
		UserMarkID:      sql.NullInt32{Int32: 2, Valid: true},
		LocationID:      sql.NullInt32{Int32: 3, Valid: true},
		Title:           sql.NullString{String: "A Title", Valid: true},
		Content:         sql.NullString{String: "The content", Valid: true},
		LastModified:    "2017-06-01T19:36:28+0200",
		Created:         "2017-06-01T19:36:28+0200",
		BlockType:       4,
		BlockIdentifier: sql.NullInt32{},
	}

	result, err := json.Marshal(m1)
	assert.NoError(t, err)
	assert.Equal(t,
		`{"type":"Note","noteId":1,"guid":"GUIDFOR1","userMarkId":{"Int32":2,"Valid":true},"locationId":{"Int32":3,"Valid":true},"title":{"String":"A Title","Valid":true},"content":{"String":"The content","Valid":true},"lastModified":"2017-06-01T19:36:28+0200","created":"2017-06-01T19:36:28+0200","blockType":4,"blockIdentifier":{"Int32":0,"Valid":false}}`,
		string(result))
}

func TestV2NoteDates(t *testing.T) {
	note := &Note{Created: "2026-12-01T10:15:00+0100", LastModified: "2027-01-01T10:01:02.321Z"}
	rows := []Model{note}
	prepareV2Rows(rows)
	assert.Equal(t, "2026-12-01T09:15:00.000Z", rows[0].(*Note).Created)
	assert.Equal(t, note.LastModified, rows[0].(*Note).LastModified)
	assert.Equal(t, "2026-12-01T10:15:00+0100", note.Created)
}
