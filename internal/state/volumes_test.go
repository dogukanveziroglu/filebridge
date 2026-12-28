package state

import "testing"

// Two volumes with one name could not be told apart on the command line, and two at one place would hide each other.
func TestOneVolumeForEachNameAndPlace(t *testing.T) {
	db := open1(t, t.TempDir())
	add := func(id, name, key, place string) error {
		_, err := db.write.Exec(`INSERT INTO volumes (id, connection, path, name, name_key, place, ours, read_only, at_start, created_at)
			VALUES (?, 'c_1', '', ?, ?, ?, 1, 1, 0, 0)`, id, name, key, place)
		return err
	}
	if err := add("v_1", "NAS", "nas", "/a/NAS"); err != nil {
		t.Fatal(err)
	}
	for what, err := range map[string]error{
		"id":    add("v_1", "b", "b", "/a/b"),
		"name":  add("v_2", "nas", "nas", "/a/nas"),
		"place": add("v_3", "c", "c", "/a/NAS"),
	} {
		if err == nil {
			t.Errorf("two volumes can have the same %s", what)
		}
	}
	if err := add("v_4", "NAS 2", "nas 2", "/a/NAS 2"); err != nil {
		t.Errorf("the second volume of a connection: %v", err)
	}
	if n := count(t, db, "SELECT count(*) FROM volumes WHERE mounted = 0"); n != 2 {
		t.Errorf("%d new volumes are not mounted, want 2", n)
	}
}
