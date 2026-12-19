package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

// The operations run with the test's own permissions, as root's would in
// the agent; validation of paths is tested in protocol.
func mustOp(t *testing.T, op protocol.FileOp) protocol.FileResult {
	t.Helper()
	if err := op.Validate(); err != nil {
		t.Fatalf("%s: %v", op.Op, err)
	}
	res, err := fileOp(op)
	if err != nil {
		t.Fatalf("%s %s: %v", op.Op, op.Path, err)
	}
	return res
}

func TestFileOps(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("hello world"), 0o640)
	os.Mkdir(filepath.Join(dir, "a-folder"), 0o755)
	os.Symlink("b.txt", filepath.Join(dir, "link"))
	syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600)

	res := mustOp(t, protocol.FileOp{Op: protocol.FileList, Path: dir})
	var names []string
	for _, e := range res.Entries {
		names = append(names, e.Name+":"+e.Type)
	}
	if strings.Join(names, " ") != "a-folder:dir b.txt:file fifo:other link:link" {
		t.Fatalf("list %v", names)
	}
	if e := res.Entries[1]; e.Size != 11 || e.Mode != "0640" || e.Owner == "" {
		t.Fatalf("entry %+v", e)
	}
	if res.Entries[3].Target != "b.txt" {
		t.Fatalf("link %+v", res.Entries[3])
	}
	if _, err := fileOp(protocol.FileOp{Op: protocol.FileList, Path: filepath.Join(dir, "b.txt")}); err == nil {
		t.Error("listed a file")
	}

	// Reads come in chunks; a FIFO isn't read.
	r := mustOp(t, protocol.FileOp{Op: protocol.FileRead, Path: filepath.Join(dir, "b.txt"), Offset: 6, Length: 100})
	if string(r.Data) != "world" || r.Size != 11 || !r.EOF {
		t.Fatalf("read %+v", r)
	}
	r = mustOp(t, protocol.FileOp{Op: protocol.FileRead, Path: filepath.Join(dir, "b.txt"), Length: 5})
	if string(r.Data) != "hello" || r.EOF {
		t.Fatalf("first chunk %+v", r)
	}
	if _, err := fileOp(protocol.FileOp{Op: protocol.FileRead, Path: filepath.Join(dir, "fifo"), Length: 5}); err == nil {
		t.Error("read a fifo")
	}

	// An upload is hidden until its last chunk, then keeps the old mode.
	target := filepath.Join(dir, "b.txt")
	id := "0123456789abcdef"
	write := func(offset int64, data string, last, overwrite bool) error {
		op := protocol.FileOp{Op: protocol.FileWrite, Path: target, UploadID: id, Offset: offset, Data: []byte(data), Last: last, Overwrite: overwrite}
		if err := op.Validate(); err != nil {
			t.Fatal(err)
		}
		_, err := fileOp(op)
		return err
	}
	if err := write(0, "new ", false, false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("upload over a file without overwrite: %v", err)
	}
	if err := write(0, "new ", false, true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "hello world" {
		t.Fatal("target changed before the last chunk")
	}
	if err := write(10, "gap", false, true); err == nil {
		t.Fatal("out-of-order chunk accepted")
	}
	if _, err := os.Stat(protocol.UploadTemp(target, id)); !os.IsNotExist(err) {
		t.Fatal("a failed chunk left its temporary file")
	}
	write(0, "new ", false, true)
	if err := write(4, "content", true, true); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(target)
	fi, _ := os.Stat(target)
	if string(b) != "new content" || fi.Mode().Perm() != 0o640 {
		t.Fatalf("after upload %q %v", b, fi.Mode())
	}
	// A new file gets 0644; an aborted upload leaves nothing.
	target = filepath.Join(dir, "fresh.txt")
	if err := write(0, "x", true, false); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o644 {
		t.Fatalf("new file mode %v", fi.Mode())
	}
	target = filepath.Join(dir, "aborted.bin")
	write(0, "part", false, false)
	mustOp(t, protocol.FileOp{Op: protocol.FileAbort, Path: target, UploadID: id})
	if entries, _ := os.ReadDir(dir); len(entries) != 5 { // a-folder, b.txt, fifo, link, fresh.txt
		t.Fatalf("%d entries after abort", len(entries))
	}

	// Folders, renames, permissions and deletes.
	sub := filepath.Join(dir, "a-folder", "sub")
	mustOp(t, protocol.FileOp{Op: protocol.FileMkdir, Path: sub})
	if _, err := fileOp(protocol.FileOp{Op: protocol.FileMkdir, Path: sub}); err == nil {
		t.Error("mkdir twice")
	}
	mustOp(t, protocol.FileOp{Op: protocol.FileRename, Path: filepath.Join(dir, "fresh.txt"), To: filepath.Join(sub, "moved.txt")})
	if _, err := fileOp(protocol.FileOp{Op: protocol.FileRename, Path: filepath.Join(sub, "moved.txt"), To: filepath.Join(dir, "b.txt")}); err == nil {
		t.Error("rename over an existing file")
	}
	mustOp(t, protocol.FileOp{Op: protocol.FileChmod, Path: filepath.Join(sub, "moved.txt"), Mode: 0o4750})
	if fi, _ := os.Stat(filepath.Join(sub, "moved.txt")); fi.Mode().Perm() != 0o750 || fi.Mode()&os.ModeSetuid == 0 {
		t.Fatalf("chmod %v", fi.Mode())
	}
	if _, err := fileOp(protocol.FileOp{Op: protocol.FileChmod, Path: filepath.Join(dir, "link"), Mode: 0o777}); err == nil {
		t.Error("chmod through a link")
	}
	// Deleting a link removes the link, not what it points to.
	mustOp(t, protocol.FileOp{Op: protocol.FileDelete, Path: filepath.Join(dir, "link")})
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); err != nil {
		t.Fatal("delete followed the link")
	}
	mustOp(t, protocol.FileOp{Op: protocol.FileDelete, Path: filepath.Join(dir, "a-folder")})
	if _, err := os.Stat(filepath.Join(dir, "a-folder")); !os.IsNotExist(err) {
		t.Fatal("folder not deleted")
	}
	if _, err := fileOp(protocol.FileOp{Op: protocol.FileDelete, Path: filepath.Join(dir, "missing")}); err == nil || strings.Contains(err.Error(), "lstat") {
		t.Errorf("missing delete: %v", err)
	}
}
