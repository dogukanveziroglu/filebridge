package nfs3test

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

func TestExclusiveCreate(t *testing.T) {
	ctx := t.Context()
	tree := NewTree(map[string]string{"old": "content"})
	root := tree.root.handle
	how := nfs3.Create{Verifier: new(nfs3.Verifier)}
	if _, err := tree.Create(ctx, nil, root, "old", how); err != nfs3.ErrExist {
		t.Errorf("zero verifier for an ordinary file: %v", err)
	}
	first, err := tree.Create(ctx, nil, root, "new", how)
	if err != nil {
		t.Fatal(err)
	}
	how.Verifier[0] = 1
	if _, err := tree.Create(ctx, nil, root, "new", how); err != nfs3.ErrExist {
		t.Errorf("another verifier: %v", err)
	}
	how.Verifier[0] = 0
	if again, err := tree.Create(ctx, nil, root, "new", how); err != nil || again.Handle != first.Handle || *again.Attr != *first.Attr {
		t.Errorf("repeated create: %+v, %v", again, err)
	}
}

func TestRenameToTheSameFile(t *testing.T) {
	ctx := t.Context()
	tree := NewTree(map[string]string{"a": "content"})
	root := tree.root.handle
	file := tree.root.children["a"]
	if _, _, err := tree.Link(ctx, file.handle, root, "b"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if _, _, err := tree.Rename(ctx, root, "a", root, name); err != nil {
			t.Fatal(err)
		}
		if tree.root.children["a"] != file || tree.root.children["b"].item != file.item || file.Links != 2 {
			t.Fatalf("renaming a to %s changed its links or cookies", name)
		}
	}
}

func TestRenameIntoItself(t *testing.T) {
	ctx := t.Context()
	tree := NewTree(map[string]string{"a/b/": ""})
	a := tree.root.children["a"].item
	b := a.children["b"].item
	for _, dir := range []*item{a, b} {
		if _, _, err := tree.Rename(ctx, tree.root.handle, "a", dir.handle, "new"); err != nfs3.ErrInval {
			t.Fatalf("moving a directory into its own tree: %v", err)
		}
		if a.parent != tree.root || b.parent != a || tree.root.children["a"].item != a || dir.children["new"] != nil {
			t.Fatal("the failed rename changed the tree")
		}
	}
}
