package store

import (
	"bufio"
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const saverFolder = "FILEBRIDGE_TEST_SAVER"

// saverConfig has the same key in every process.
func saverConfig(dir string) Config {
	keys := newSource("file")
	keys.keys[keyPath] = bytes.Repeat([]byte{7}, 32)
	return Config{Dir: dir, KeyFiles: keys, WithoutSecrets: onlyHost}
}

// TestSaver is the process that TestKillDuringASave kills. It saves without a pause and
// prints the number of every change that the store has confirmed.
func TestSaver(t *testing.T) {
	dir := os.Getenv(saverFolder)
	if dir == "" {
		t.Skip("only runs as the child of TestKillDuringASave")
	}
	s := openAndWait(saverConfig(dir))
	c, err := s.Connection("c_1")
	must(t, err)
	n, err := strconv.Atoi(c.Options["n"])
	must(t, err)
	for {
		n++
		must(t, s.SetOption("c_1", "n", strconv.Itoa(n)))
		fmt.Println("saved", n)
		// A change that also writes the copy.
		must(t, s.Trust(TrustedKey{Address: "192.0.2.1:22", Key: strconv.Itoa(n)}))
		fmt.Println("trusted", n)
		must(t, s.Edit("c_1", nil, func(c *Connection) error {
			c.Label, c.Note, c.Groups = strconv.Itoa(n), strconv.Itoa(n), []string{strconv.Itoa(n)}
			return nil
		}))
		fmt.Println("edited", n)
	}
}

// Whenever a process is killed, the old or the new file is there, never a broken one, and no
// confirmed change is lost.
func TestKillDuringASave(t *testing.T) {
	dir := t.TempDir()
	cfg := saverConfig(dir)
	must(t, Create(t.Context(), dir, cfg.KeyFiles, keyPath))
	s := openAndWait(cfg)
	// Large, so that a save takes long enough to be hit.
	must(t, s.Add(Connection{ID: "c_1", Label: "0", Options: map[string]string{"n": "0", "large": strings.Repeat("x", 1<<20)}}))
	must(t, s.Close())
	unfinished := func() bool {
		left, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
		return len(left) > 0
	}

	const rounds = 40
	hits := 0
	trusted, edited := 0, 0 // the last ones that were confirmed, also in an earlier round
	for round := range rounds {
		child := exec.Command(os.Args[0], "-test.run=^TestSaver$")
		child.Env = append(os.Environ(), saverFolder+"="+dir)
		out, err := child.StdoutPipe()
		must(t, err)
		must(t, child.Start())
		kill := func() {
			if round%2 == 0 {
				time.Sleep(time.Duration(rand.IntN(20_000)) * time.Microsecond)
			} else {
				for start := time.Now(); !unfinished() && time.Since(start) < 5*time.Second; {
				}
			}
			child.Process.Kill()
		}
		saved := 0 // the last one that was confirmed
		for lines := bufio.NewScanner(out); lines.Scan(); {
			if saved == 0 {
				go kill()
			}
			fmt.Sscanf(lines.Text(), "saved %d", &saved)
			fmt.Sscanf(lines.Text(), "trusted %d", &trusted)
			fmt.Sscanf(lines.Text(), "edited %d", &edited)
		}
		child.Wait()
		if saved == 0 {
			t.Fatal("the process has saved nothing")
		}
		if unfinished() {
			hits++
		}

		s := openAndWait(cfg)
		wantState(t, s, Ready)
		c, err := s.Connection("c_1")
		must(t, err)
		if n, _ := strconv.Atoi(c.Options["n"]); n < saved || n > saved+1 {
			t.Fatalf("round %d: change %d was confirmed, the file has %d", round, saved, n)
		}
		key, _, err := s.TrustedKey("192.0.2.1:22")
		must(t, err)
		n, _ := strconv.Atoi(key.Key)
		if n < trusted || n > saved {
			t.Fatalf("round %d: key %d was confirmed, the file has %d", round, trusted, n)
		}
		trusted = n
		n, _ = strconv.Atoi(c.Label)
		if n < edited || n > trusted {
			t.Fatalf("round %d: the edit %d was confirmed, the file has %d", round, edited, n)
		}
		if n > 0 && (c.Note != c.Label || !slices.Equal(c.Groups, []string{c.Label})) {
			t.Fatalf("round %d: only a part of the edit is there: %q, %q, %q", round, c.Label, c.Note, c.Groups)
		}
		edited = n
		must(t, s.Close())
		(&testStore{t: t, cfg: cfg}).copy().Close() // the copy is never broken either
	}
	t.Logf("%d of %d kills came during a save", hits, rounds)
	if hits == 0 {
		t.Error("no kill came during a save, so this test proves nothing")
	}
}
