package catalog

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed example/note.create.json
var note []byte

//go:embed example/deployment.json.tmpl
var template []byte

func Init(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	deployment := filepath.Join(dir, "deployment.json")
	if _, err := os.Lstat(deployment); !os.IsNotExist(err) {
		return fmt.Errorf("cannot create %s", deployment)
	}
	if err := writeNew(filepath.Join(dir, "note.create.json"), note); err != nil {
		return err
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(note))
	return writeNew(deployment, bytes.Replace(template, []byte("PIN"), []byte(pin), 1))
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
