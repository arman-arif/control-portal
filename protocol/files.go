package protocol

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The file manager. Every operation is one direct job: in a site's home as
// the site user, or anywhere as root when Site is nil (root tools). The
// agent runs it in a helper process with that user's permissions.
const ActionFilesOp = "files.op" // params: FileOp; result: FileResult

// File operations.
const (
	FileList   = "list"
	FileRead   = "read"  // Offset, Length: at most MaxFileChunk bytes
	FileWrite  = "write" // UploadID, Offset, Data; Last renames the upload onto Path
	FileAbort  = "abort" // UploadID: removes an unfinished upload
	FileMkdir  = "mkdir"
	FileRename = "rename" // Path to To, never over an existing file
	FileDelete = "delete" // a file, or a folder with everything in it
	FileChmod  = "chmod"  // Mode
)

const (
	// MaxFileChunk keeps a chunk, base64 in JSON, under the 1 MiB
	// WebSocket message limit.
	MaxFileChunk = 512 << 10
	MaxListed    = 5000
)

type FileOp struct {
	Site      *Site  `json:"site,omitempty"`
	Op        string `json:"op"`
	Path      string `json:"path"`
	To        string `json:"to,omitempty"`
	Offset    int64  `json:"offset,omitempty"`
	Length    int    `json:"length,omitempty"`
	Data      []byte `json:"data,omitempty"`
	UploadID  string `json:"upload_id,omitempty"`
	Last      bool   `json:"last,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
	Mode      uint32 `json:"mode,omitempty"`
}

type FileEntry struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // file, dir, link or other
	Size    int64  `json:"size"`
	Mode    string `json:"mode"` // permission bits in octal, such as 0644
	ModTime int64  `json:"mtime"`
	Owner   string `json:"owner"`
	Target  string `json:"target,omitempty"` // where a link points
}

type FileResult struct {
	Entries   []FileEntry `json:"entries,omitempty"`
	Truncated bool        `json:"truncated,omitempty"` // more than MaxListed entries
	Data      []byte      `json:"data,omitempty"`
	Size      int64       `json:"size"` // the whole file's size, for read
	EOF       bool        `json:"eof,omitempty"`
}

// FileBase is the folder a file operation is kept inside: the site user's
// home, or / for root.
func FileBase(site *Site) string {
	if site == nil {
		return "/"
	}
	return site.HomeDir()
}

var uploadID = regexp.MustCompile(`^[a-f0-9]{16,64}$`)

// CleanFilePath checks that p is an absolute, clean path inside base and
// returns it.
func CleanFilePath(base, p string) (string, error) {
	if p == "" || len(p) > 4096 || !utf8.ValidString(p) || strings.ContainsRune(p, 0) {
		return "", errors.New("invalid path")
	}
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("path %q must start with /", p)
	}
	c := path.Clean(p)
	if c != base && !strings.HasPrefix(c, strings.TrimSuffix(base, "/")+"/") {
		return "", fmt.Errorf("%s is outside %s", c, base)
	}
	return c, nil
}

// UploadTemp is the hidden file an upload is written to, in the same folder
// as its target, until it is complete.
func UploadTemp(target, id string) string {
	dir, name := path.Split(target)
	if len(name) > 150 {
		name = name[:150]
	}
	return dir + "." + name + ".keel-upload-" + id
}

func (o *FileOp) Validate() error {
	if o.Site != nil {
		if err := o.Site.Validate(); err != nil {
			return err
		}
	}
	base := FileBase(o.Site)
	var err error
	if o.Path, err = CleanFilePath(base, o.Path); err != nil {
		return err
	}
	needsChild := func() error {
		if o.Path == base || o.Path == "/" {
			return errors.New("not on the top folder itself")
		}
		return nil
	}
	switch o.Op {
	case FileList:
	case FileRead:
		if o.Offset < 0 || o.Length < 1 || o.Length > MaxFileChunk {
			return fmt.Errorf("read between 1 and %d bytes from a non-negative offset", MaxFileChunk)
		}
	case FileWrite, FileAbort:
		if !uploadID.MatchString(o.UploadID) {
			return errors.New("invalid upload id")
		}
		if o.Offset < 0 || len(o.Data) > MaxFileChunk {
			return fmt.Errorf("write at most %d bytes at a non-negative offset", MaxFileChunk)
		}
		return needsChild()
	case FileMkdir, FileDelete:
		return needsChild()
	case FileRename:
		if o.To, err = CleanFilePath(base, o.To); err != nil {
			return err
		}
		if o.To == base || strings.HasPrefix(o.To, o.Path+"/") {
			return errors.New("a folder can't move into itself")
		}
		return needsChild()
	case FileChmod:
		if o.Mode > 0o7777 {
			return errors.New("the mode is at most 7777")
		}
	default:
		return fmt.Errorf("unknown file operation %q", o.Op)
	}
	return nil
}
