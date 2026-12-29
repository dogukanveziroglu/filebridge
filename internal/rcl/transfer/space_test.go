package transfer

import (
	"encoding/binary"
	"net/http"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestSpace(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	space := func(at wire.Location) (total, free int64) {
		t.Helper()
		got, err := files.Space(t.Context(), at)
		if err != nil {
			t.Fatal(err)
		}
		total, free = -1, -1
		if got.Total != nil {
			total = *got.Total
		}
		if got.Free != nil {
			free = *got.Free
		}
		return total, free
	}

	ssh := openSSH(t, nil)
	ssh.write("docs/a", "A")
	disk := localDisk(t)
	total, _ := space(disk.at(""))
	for name, at := range map[string]wire.Location{"the root": ssh.at(""), "a folder": ssh.at("docs"), "the disk": disk.at("")} {
		// Others write to this disk meanwhile, so only its size is certain.
		if got, free := space(at); got <= 0 || got != total || free <= 0 || free > got {
			t.Errorf("%s: %d bytes, %d are free, want %d", name, got, free, total)
		}
	}
	_, err := files.Space(t.Context(), ssh.at("nothing"))
	if err == nil {
		t.Error("a folder that is not there has room")
	}

	var size, blocks, available uint64
	strange := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnAnswer: func(request byte, packet []byte) []byte {
		const extended, reply = 200, 201
		if request == extended && packet[4] == reply {
			numbers := packet[9:] // the size of a block, that of a part of one in which the server counts, and how many there are, free and available
			binary.BigEndian.PutUint64(numbers[8:], size)
			binary.BigEndian.PutUint64(numbers[16:], blocks)
			binary.BigEndian.PutUint64(numbers[32:], available)
		}
		return packet
	}})
	for name, test := range map[string]struct {
		size, blocks, available uint64
		total, free             int64
	}{
		"a usual disk":           {4096, 100, 7, 409600, 7 * 4096},
		"a full one":             {4096, 100, 0, 409600, 0},
		"the largest one":        {1, 1<<63 - 1, 1<<63 - 1, 1<<63 - 1, 1<<63 - 1},
		"too large for a number": {4096, 1 << 63 / 4096, 1, -1, -1},
		"far too large":          {4096, 1<<64/4096 + 1, 1, -1, -1},
		"with too much room":     {4096, 100, 1<<64/4096 + 1, -1, -1},
		"blocks without a size":  {0, 100, 7, -1, -1},
	} {
		size, blocks, available = test.size, test.blocks, test.available
		if total, free := space(strange.at("")); total != test.total || free != test.free {
			t.Errorf("%s: got %d and %d", name, total, free)
		}
	}

	quota := ""
	dav := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "PROPFIND" || r.Header.Get("Depth") != "0" {
			return false
		}
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<d:multistatus xmlns:d="DAV:"><d:response><d:href>/</d:href><d:propstat><d:prop>` + quota +
			`</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`))
		return true
	})
	for text, want := range map[string][2]int64{
		"<d:quota-available-bytes>70</d:quota-available-bytes><d:quota-used-bytes>30</d:quota-used-bytes>":                  {100, 70},
		"<d:quota-available-bytes>-3</d:quota-available-bytes><d:quota-used-bytes>30</d:quota-used-bytes>":                  {-1, -1},
		"<d:quota-available-bytes>9223372036854775807</d:quota-available-bytes><d:quota-used-bytes>30</d:quota-used-bytes>": {-1, 1<<63 - 1},
		"": {-1, -1},
	} {
		quota = text
		if total, free := space(dav.at("")); total != want[0] || free != want[1] {
			t.Errorf("%s: got %d and %d", text, total, free)
		}
	}

	store, _ := objectStore(t, nil)
	memory, _ := sftpServer(t, testssh.Config{}) // does not know it
	for name, at := range map[string]wire.Location{"s3": store.at(""), "ftp": ftpServer(t, ftpConfig{}).at(""), "sftp": memory.at("")} {
		if total, free := space(at); total != -1 || free != -1 {
			t.Errorf("%s: got %d and %d", name, total, free)
		}
	}

	bad := connect(t, "sftp", "/", map[string]string{"host": "127.0.0.1", "port": "1", "user": "u", "pass": ""})
	_, err = files.Space(t.Context(), wire.Location{Connection: bad})
	if err == nil || strings.Contains(err.Error(), "internal") {
		t.Errorf("a server that is away: %v", err)
	}
}
