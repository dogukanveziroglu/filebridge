package linked

import (
	"cmp"
	_ "embed"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode"
)

// gpl is the text that the LGPL 3 is an addition to, and wants beside every copy. The module that has the LGPL comes without it.
//
//go:embed gpl-3.0.txt
var gpl string

// Package is a package of npm in the screens, as ui/dev/licences.ts writes it down.
type Package struct{ Name, Version, Licence, Text string }

// part is something of others that the program contains.
type part struct {
	name, version, licences string
	texts                   []string
}

const introduction = `This is the software of others that is in filebridge for %s, with the terms under which each of them may be used and
handed on. First comes the list, then all texts. A text that several of them share is there once.

The source of a module of Go is at https://proxy.golang.org/NAME/@v/VERSION.zip, with an exclamation mark and the small letter in place of
each capital one, and the source of a package of npm at https://www.npmjs.com/package/NAME/v/VERSION. filebridge has changed none of them.
These have licences that want the source to be named (MPL 2.0, LGPL 3.0):
%s
`

// winfsp is what WinFsp asks of a program that uses it: https://github.com/winfsp/winfsp/blob/master/License.txt
const winfsp = `
filebridge does not contain WinFsp. If you have installed it, folders of servers become drives with it:
WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos, https://github.com/winfsp/winfsp
`

// Text writes down what is in the program for one target, with all licences.
func Text(target string, modules map[string]Module, reviewed map[string]Entry, packages []Package) (string, error) {
	var parts []part
	var sources strings.Builder
	for _, path := range slices.Sorted(maps.Keys(modules)) {
		m, e := modules[path], reviewed[path]
		p := part{name: path, version: m.Version, licences: strings.Join(e.Licences, ", ")}
		for _, file := range m.Files {
			data, err := os.ReadFile(file)
			if err != nil {
				return "", err
			}
			p.texts = append(p.texts, string(data))
		}
		if exceptions[path] != "" {
			fmt.Fprintf(&sources, "  %s: https://proxy.golang.org/%s/@v/%s.zip\n", exceptions[path], escaped(path), escaped(m.Version))
		}
		if slices.Contains(e.Licences, "LGPL-3.0") {
			p.texts = append(p.texts, gpl)
		}
		parts = append(parts, p)
	}
	for _, p := range slices.SortedFunc(slices.Values(packages), func(a, b Package) int { return cmp.Compare(a.Name, b.Name) }) {
		parts = append(parts, part{p.Name + " (in the screens)", p.Version, p.Licence, []string{p.Text}})
	}

	var out strings.Builder
	fmt.Fprintf(&out, introduction, target, sources.String())
	if strings.HasPrefix(target, "windows/") {
		out.WriteString(winfsp)
	}
	out.WriteString("\n")
	names, texts := make(map[string][]string), []string(nil)
	for _, p := range parts {
		if !slices.ContainsFunc(p.texts, func(text string) bool { return tidy(text) != "" }) {
			return "", fmt.Errorf("the licence files of %s are empty", p.name)
		}
		fmt.Fprintf(&out, "  %s %s: %s\n", p.name, p.version, p.licences)
		for _, text := range p.texts {
			text = tidy(text)
			if text == "" {
				continue // Oracle has an empty notice
			}
			if names[text] == nil {
				texts = append(texts, text)
			}
			if name := p.name + " " + p.version; !slices.Contains(names[text], name) {
				names[text] = append(names[text], name)
			}
		}
	}
	for _, text := range texts {
		fmt.Fprintf(&out, "\n%s\n%s\n\n%s\n", strings.Repeat("=", 100), strings.Join(names[text], "\n"), text)
	}
	return out.String(), nil
}

// escaped is a path or a version as the servers for modules want it: https://go.dev/ref/mod#goproxy-protocol
func escaped(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsUpper(r) {
			b.WriteByte('!')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// tidy makes texts equal that differ only in the ends of their lines.
func tidy(text string) string {
	lines := strings.Split(strings.TrimPrefix(strings.ReplaceAll(text, "\r\n", "\n"), "\ufeff"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRightFunc(line, unicode.IsSpace)
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}
