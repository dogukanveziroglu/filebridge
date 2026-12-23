package queue

import "testing"

func TestIsTrash(t *testing.T) {
	for name, want := range map[string]bool{
		TrashName: true, VisibleTrashName: true, TrashName + "-op1": true, VisibleTrashName + "-op1": true,
		".Filebridge-Trash": true, "FILEBRIDGE-TRASH-OP1": true, // the same folder on many servers
		"": false, "trash": false, ".trash": false, "filebridge": false, TrashName + "es": false, "my " + TrashName: false,
	} {
		if got := IsTrash(name); got != want {
			t.Errorf("%q: %t", name, got)
		}
	}
}
