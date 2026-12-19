package protocol

import (
	"strings"
	"testing"
)

func TestCleanFilePath(t *testing.T) {
	base := "/home/k_example_com"
	for in, want := range map[string]string{
		base:                       base,
		base + "/":                 base,
		base + "/example.com/./a/": base + "/example.com/a",
		base + "/x/../example.com": base + "/example.com",
	} {
		if got, err := CleanFilePath(base, in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "relative", base + "/..", base + "/../k_other", "/home/k_example_comx", "/etc/passwd", base + "/a\x00b"} {
		if got, err := CleanFilePath(base, in); err == nil {
			t.Errorf("%q passed as %q", in, got)
		}
	}
	if got, err := CleanFilePath("/", "/etc/../root/.ssh"); err != nil || got != "/root/.ssh" {
		t.Errorf("root scope: %q %v", got, err)
	}
}

func TestFileOpValidate(t *testing.T) {
	site := &Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	home := "/home/k_example_com"
	ok := []FileOp{
		{Site: site, Op: FileList, Path: home},
		{Site: site, Op: FileRead, Path: home + "/a", Length: MaxFileChunk},
		{Site: site, Op: FileWrite, Path: home + "/a", UploadID: "0123456789abcdef", Data: []byte("x")},
		{Site: site, Op: FileRename, Path: home + "/a", To: home + "/b"},
		{Site: site, Op: FileChmod, Path: home + "/a", Mode: 0o755},
		{Op: FileDelete, Path: "/etc/keel-test"},
	}
	for _, o := range ok {
		if err := o.Validate(); err != nil {
			t.Errorf("%s %s: %v", o.Op, o.Path, err)
		}
	}
	bad := []FileOp{
		{Site: site, Op: FileList, Path: "/etc"},
		{Site: site, Op: FileDelete, Path: home},
		{Op: FileDelete, Path: "/"},
		{Site: site, Op: FileMkdir, Path: home + "/"},
		{Site: site, Op: FileRead, Path: home + "/a", Length: MaxFileChunk + 1},
		{Site: site, Op: FileRead, Path: home + "/a", Length: 10, Offset: -1},
		{Site: site, Op: FileWrite, Path: home + "/a", UploadID: "../../x", Data: []byte("x")},
		{Site: site, Op: FileWrite, Path: home + "/a", UploadID: "0123456789abcdef", Data: make([]byte, MaxFileChunk+1)},
		{Site: site, Op: FileRename, Path: home + "/a", To: "/tmp/a"},
		{Site: site, Op: FileRename, Path: home + "/a", To: home + "/a/b"},
		{Site: site, Op: FileChmod, Path: home + "/a", Mode: 0o10000},
		{Site: site, Op: "exec", Path: home},
		{Site: &Site{Domain: "x", SystemUser: "root"}, Op: FileList, Path: "/root"},
	}
	for _, o := range bad {
		if err := o.Validate(); err == nil {
			t.Errorf("%s %s %s passed", o.Op, o.Path, o.To)
		}
	}
	if tmp := UploadTemp(home+"/public/"+strings.Repeat("n", 200), "abc"); strings.Count(tmp, "n") != 150 || !strings.HasPrefix(tmp, home+"/public/.") {
		t.Errorf("temp %q", tmp)
	}
}
