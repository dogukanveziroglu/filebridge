package cryptomator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
)

// NewVault is what can be chosen for a new vault.
type NewVault struct {
	Passphrase string
	// Welcome puts a file into it that says what this folder is.
	Welcome bool
	// Longest is how many characters an encrypted name can have, or 0 for the usual 220. Some places take only 143, as an encrypted folder of a
	// NAS. Nobody can change it later.
	Longest int
}

// leastLongest is how long a short name is. With less than that, nothing would become shorter.
const leastLongest = 32

// The name and the text of that file. The apps have one too. This one is ours.
const (
	WelcomeName = "WELCOME.txt"
	WelcomeText = "This file is in a vault of Cryptomator.\r\n\r\n" +
		"If you can read this, the vault is open. What you put here is encrypted\r\n" +
		"before it leaves this computer: its content, its name, and in which folder\r\n" +
		"it is. On the server, others still see how many files and folders there\r\n" +
		"are, how large they are, about how long their names are, and when they\r\n" +
		"change.\r\n\r\n" +
		"filebridge has made this vault, and the apps of Cryptomator open it with\r\n" +
		"the same passphrase. Without the passphrase, nobody can read the files\r\n" +
		"again. You can delete this file.\r\n"
)

// Create makes a new vault of format 8 with SIV_GCM in a folder, which has to be empty. The caller has looked at that. ConfigFile comes last: as
// long as it is not there, no program takes the folder for a vault, and nobody can have put a file into it.
func Create(ctx context.Context, files Files, n NewVault) (*Vault, error) {
	if n.Passphrase == "" {
		return nil, errors.New("the passphrase is empty")
	}
	k, err := newKeys(random(keySize), random(keySize))
	if err != nil {
		return nil, err
	}
	longest := cmp.Or(n.Longest, usualLongest)
	if longest < leastLongest || longest > usualLongest {
		return nil, fmt.Errorf("encrypted names can have from %d to %d characters, and not %d", leastLongest, usualLongest, longest)
	}
	c := config{Format: 8, Longest: longest, ID: newID(), Cipher: SIVGCM}
	v, err := newVault(token{config: c}.info(), k)
	if err != nil {
		return nil, err
	}
	if err := v.create(ctx, files, n, c); err != nil {
		v.Lock()
		return nil, err
	}
	return v, nil
}

func (v *Vault) create(ctx context.Context, files Files, n NewVault, c config) error {
	key, err := v.keys.write(n.Passphrase, noVersion, nil)
	if err != nil {
		return err
	}
	signed, err := writeConfig(c, v.keys)
	if err != nil {
		return err
	}
	root := v.Root()
	path, err := root.Path()
	if err != nil {
		return err
	}
	if err := files.MakeFolder(ctx, path); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	type file struct {
		path    string
		content []byte
	}
	backup, err := root.Backup()
	if err != nil {
		return err
	}
	all := []file{{path + "/" + BackupFile, backup}}
	if n.Welcome {
		name, err := root.Name(WelcomeName)
		if err != nil {
			return err
		}
		text, err := v.SealSmall([]byte(WelcomeText))
		if err != nil {
			return err
		}
		all = append(all, file{path + "/" + name.Content(), text})
	}
	for _, f := range append(all, file{KeyFile, key}, file{ConfigFile, signed}) {
		if err := files.Create(ctx, f.path, f.content); err != nil && !isThere(ctx, files, f.path, f.content) {
			return fmt.Errorf("%s: %w", f.path, err)
		}
	}
	return nil
}
