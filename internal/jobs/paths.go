package jobs

import (
	"fmt"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
)

// This file has what the others need for paths. They are those of the sides, or keys as in folders.path, see compare.Key.

func joined(folder, name string) string {
	if folder == "" {
		return name
	}
	return folder + "/" + name
}

// lastOfPath cuts off the last name of a path.
func lastOfPath(path string) (folder, name string) {
	i := strings.LastIndexByte(path, '/')
	return path[:max(i, 0)], path[i+1:]
}

// belowRoot puts a path relative to a side below its root, and fromRoot is the opposite.
func belowRoot(root, path string) string { return strings.Trim(root+"/"+path, "/") }

func fromRoot(root, path string) string {
	if root == "" {
		return path
	}
	return strings.TrimPrefix(strings.TrimPrefix(path, root), "/")
}

func lastName(s *compare.Saved) string {
	path := string(s.Path)
	return path[strings.LastIndexByte(path, '/')+1:]
}

// keyOfPath makes the key of a path from those of its names, as folders.path has it.
func keyOfPath(key func(name string) string, path string) string {
	if path == "" {
		return ""
	}
	all := strings.Split(path, "/")
	for i, name := range all {
		all[i] = key(name)
	}
	return strings.Join(all, "/")
}

// placeKeys returns the keys that the path of a place can have in the table folders. Only the look knows whether case counts, so there are two.
func placeKeys(place string) []string {
	return slices.Compact([]string{compare.Key(true)(place), compare.Key(false)(place)})
}

// isAtOrBelow reports whether a path is one of some places, or in one.
func isAtOrBelow(path string, places []string) bool {
	return slices.ContainsFunc(places, func(place string) bool { return place == "" || path == place || strings.HasPrefix(path, place+"/") })
}

// below is a condition for a folder and everything in it, on a column with the keys of paths, and belowArgs has its values. The first two are for the
// index, and what lies between them and is not in the folder is beside it, such as "a b" for "a". With an OR alone, SQLite goes through all paths of the
// run, each time.
func below(column string) string {
	return fmt.Sprintf("(%[1]s >= ? AND %[1]s < ? AND (%[1]s = ? OR %[1]s > ?))", column)
}

func belowArgs(path string) []any {
	if path == "" {
		return []any{"", []byte{0}, "", ""} // everything: for SQLite, no text comes after something that is none
	}
	return []any{path, path + "0", path, path + "/"} // the 0 comes right after the slash
}
