//go:build ignore

// This program copies the built web screens from ui/dist to dist, because Go embeds only
// files below its own package. "go generate" runs it in the folder of this file.
package main

import (
	"io/fs"
	"log"
	"os"
	"path/filepath"
)

func main() {
	log.SetFlags(0)
	const from, to = "../../ui/dist", "dist"
	// It empties a folder below, so it runs nowhere else.
	if _, err := os.Stat("webui.go"); err != nil {
		log.Fatal("run this with: go generate ./internal/webui")
	}
	if _, err := os.Stat(filepath.Join(from, "index.html")); err != nil {
		log.Fatalf("the web screens are not built (%v); run \"npm ci --ignore-scripts\" and \"npm run build\" in ui first", err)
	}
	// Files of an older build have other names and would stay in the program. The Root
	// cannot delete anything outside of the folder.
	old, err := os.OpenRoot(to)
	if err != nil {
		log.Fatal(err)
	}
	defer old.Close()
	entries, err := fs.ReadDir(old.FS(), ".")
	if err != nil {
		log.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == ".gitignore" {
			continue
		}
		if err := old.RemoveAll(entry.Name()); err != nil {
			log.Fatal(err)
		}
	}
	if err := os.CopyFS(to, os.DirFS(from)); err != nil {
		log.Fatal(err)
	}
}
