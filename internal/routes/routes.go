// Package routes 寫 mc-router 的分流檔。
package routes

import (
	"encoding/json"
	"os"
	"path/filepath"
)

const Domain = ".mc.onlte.com"

// Write 收「名字 → ip:port」，先寫暫存檔再改名，mc-router 不會讀到寫一半的內容。
func Write(path string, m map[string]string) error {
	full := map[string]string{}
	for name, addr := range m {
		full[name+Domain] = addr
	}
	b, err := json.Marshal(map[string]any{"mappings": full})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".routes-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if e := f.Chmod(0o644); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
