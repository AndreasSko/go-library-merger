package model

import (
	"errors"
	"io"
	"os"

	"github.com/klauspost/compress/zip"
)

type zipEntry struct{ source, name string }

func zipFiles(filename string, files []zipEntry) (err error) {
	newZipFile, err := os.Create(filename)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, newZipFile.Close())
		if err != nil {
			// Don't leave a broken backup behind that could be restored later
			_ = os.Remove(filename)
		}
	}()

	// Close writes the ZIP's central directory, so its error must not be
	// ignored: without it the file is unreadable.
	zipWriter := zip.NewWriter(newZipFile)
	for _, file := range files {
		if err := addFileToZip(zipWriter, file); err != nil {
			return errors.Join(err, zipWriter.Close())
		}
	}
	return zipWriter.Close()
}

func addFileToZip(zipWriter *zip.Writer, entry zipEntry) error {
	fileToZip, err := os.Open(entry.source)
	if err != nil {
		return err
	}
	defer fileToZip.Close()

	// Get the file information
	info, err := fileToZip.Stat()
	if err != nil {
		return err
	}

	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}

	header.Name = entry.name
	header.Method = zip.Deflate

	writer, err := zipWriter.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(writer, fileToZip)
	return err
}
