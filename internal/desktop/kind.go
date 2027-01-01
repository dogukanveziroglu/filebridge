package desktop

import (
	"bytes"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/preview"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file decides what becomes of a file: its usual program opens it, the text editor does, or nothing. All of it comes from a server, so a name, the
// first bytes and the type are only reasons against the usual program, and never for a start.

type kind int

const (
	usual   kind = iota // what the system opens it with
	text                // the text editor: programs run such a file or show it, and somebody who edits it means the text
	program             // nothing
)

// programs are the endings of files that some system starts, installs or follows to another place.
var programs = strings.Fields(`
	exe com scr pif cpl msi msp mst msix msixbundle appx appxbundle appinstaller application appref-ms gadget
	lnk url website desklink mapimail library-ms search-ms searchconnector-ms settingcontent-ms theme themepack scf
	vbs vbe vb jse wsf wsh wsc ws sct hta chm hlp its inf reg xbap xll ade adp mde mdt mda shb shs msc msh diagcab ps1xml psc1 psd1 psm1 pyc pyo pyz pyzw pyd dll sys drv ocx
	app pkg mpkg dmg terminal term inetloc fileloc webloc afploc mailloc scpt scptd workflow action osx kext prefpane saver mobileconfig configprofile
	jar jnlp class appimage run bundle elf ko so deb rpm snap flatpak flatpakref flatpakrepo apk xpi crx iso img vhd vhdx`)

// texts are the endings of texts that some system runs, or that a browser shows.
var texts = strings.Fields(`
	html htm xhtml xht shtml mht mhtml svg svgz xml xsl xslt json js mjs cjs
	sh bash zsh fish ksh csh tcsh command tool desktop bat cmd ps1 ahk awk
	py pyw rb pl pm php php3 php4 php5 phtml lua tcl r jl groovy gvy applescript`)

// shown are those of them that TextEdit would show as a formatted page, and write anew when it saves.
var shown = []string{"html", "htm", "xhtml", "xht", "shtml", "mht", "mhtml", "svg", "svgz"}

// ending returns what follows the last dot of a name, in small letters. Windows leaves out dots and blanks at the end of a name.
func ending(name string) string {
	name = strings.ToLower(strings.TrimRight(name, ". "))
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		return strings.TrimSpace(name[i+1:])
	}
	return ""
}

// isText reports whether a file with this ending, which begins with a dot, goes to the text editor.
func isText(ending string) bool { return slices.Contains(texts, strings.TrimPrefix(ending, ".")) }

func errProgram(name string) error {
	return wire.Errorf(wire.CodeCannotOpen, "“%s” is a program, or leads to one, and filebridge starts none. You can copy it to this computer and look at it there.", name)
}

func errTextEdit() error {
	return wire.Errorf(wire.CodeCannotOpen, "TextEdit would show this page and not its text, and change it when you save. filebridge cannot open it in another editor yet. Use “filebridge edit” in a terminal.")
}

// CheckName refuses a file that is certainly not opened, before anybody fetches it.
func CheckName(name string) error {
	name = path.Base(name)
	end := ending(name)
	if slices.Contains(programs, end) || isDangerous("."+end) {
		return errProgram(name)
	}
	if runtime.GOOS == "darwin" && slices.Contains(shown, end) {
		return errTextEdit()
	}
	return nil
}

// starts are the first bytes of programs for Windows, Linux and macOS, of Java, and of a link of Windows to something else.
var starts = []string{"MZ", "\x7fELF", "\xfe\xed\xfa\xce", "\xfe\xed\xfa\xcf", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe", "\xbe\xba\xfe\xca", "\xca\xfe\xba\xbf",
	"L\x00\x00\x00\x01\x14\x02\x00", "!<arch>\ndebian", "\xed\xab\xee\xdb", "\x1bLua", "dex\n"}

// kindOf decides about a file by its name and its first bytes. The system can know more, see isProgramOf.
func kindOf(name string, head []byte, isWhole bool) kind {
	end := ending(name)
	switch {
	case slices.Contains(programs, end) || isDangerous("."+end):
		return program
	case slices.ContainsFunc(starts, func(start string) bool { return bytes.HasPrefix(head, []byte(start)) }):
		if _, _, isText := preview.Decode(head, isWhole); !isText || !bytes.HasPrefix(head, []byte("MZ")) { // a text can begin with these two letters
			return program
		}
	}
	_, _, isText := preview.Decode(head, isWhole)
	switch {
	case slices.Contains(texts, end), bytes.HasPrefix(head, []byte("#!")), isText && bytes.HasPrefix(bytes.TrimLeft(head, "\xef\xbb\xbf \t\r\n"), []byte("[Desktop Entry]")):
		return text
	case end == "" && !isText:
		return program // nobody says what it is, and Linux would look for itself
	case end == "":
		return text
	}
	return usual
}

// look reads the beginning of a file.
func look(file string) (k kind, err error) {
	info, err := os.Lstat(file)
	if err != nil {
		return program, err
	}
	if !info.Mode().IsRegular() { // such as an app, which is a folder
		return program, nil
	}
	f, err := os.Open(file)
	if err != nil {
		return program, err
	}
	defer f.Close()
	head := make([]byte, 8<<10)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return program, err
	}
	return kindOf(path.Base(strings.ReplaceAll(file, `\`, "/")), head[:n], n < len(head)), nil
}
