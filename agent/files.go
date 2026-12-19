package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// The file manager runs each operation in a helper process, `keel-agent
// fileop`, started as the site's user, so the operating system decides
// what it may touch. Root operations (root tools) run in the agent itself.

type fileOpReply struct {
	Result protocol.FileResult `json:"result"`
	Error  string              `json:"error,omitempty"`
}

// runFileHelper carries out an operation with the right user's
// permissions; a variable so tests can run it in-process.
var runFileHelper = func(ctx context.Context, op protocol.FileOp) (protocol.FileResult, error) {
	if op.Site == nil {
		return fileOp(op)
	}
	exe, err := os.Executable()
	if err != nil {
		return protocol.FileResult{}, err
	}
	cmd, err := siteUserCommand(ctx, *op.Site, exe, "fileop")
	if err != nil {
		return protocol.FileResult{}, err
	}
	cmd.Dir = op.Site.HomeDir()
	cmd.Env = []string{"HOME=" + op.Site.HomeDir(), "USER=" + op.Site.SystemUser, rootPath, "LANG=C.UTF-8"}
	in, _ := json.Marshal(op)
	cmd.Stdin = bytes.NewReader(in)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return protocol.FileResult{}, fmt.Errorf("file helper: %v %s", err, strings.TrimSpace(errOut.String()))
	}
	var reply fileOpReply
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
		return protocol.FileResult{}, fmt.Errorf("file helper: %v", err)
	}
	if reply.Error != "" {
		return reply.Result, errors.New(reply.Error)
	}
	return reply.Result, nil
}

func runFilesJob(ctx context.Context, job protocol.Job) protocol.JobResult {
	var op protocol.FileOp
	if err := json.Unmarshal(job.Params, &op); err != nil {
		return protocol.JobResult{Error: "malformed params"}
	}
	if err := op.Validate(); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	if op.Site != nil {
		if _, err := lookupUser(op.Site.SystemUser); err != nil {
			return protocol.JobResult{Error: "user " + op.Site.SystemUser + " does not exist; is the site set up?"}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	res, err := runFileHelper(ctx, op)
	if err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	result, _ := json.Marshal(res)
	return protocol.JobResult{OK: true, Result: result}
}

// cmdFileOp is `keel-agent fileop`: one operation read from stdin, its
// reply written to stdout, with the permissions of whoever started it.
func cmdFileOp() {
	var op protocol.FileOp
	var reply fileOpReply
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 2<<20)).Decode(&op); err != nil {
		reply.Error = "malformed request"
	} else if err := op.Validate(); err != nil {
		reply.Error = err.Error()
	} else if reply.Result, err = fileOp(op); err != nil {
		reply.Error = err.Error()
	}
	json.NewEncoder(os.Stdout).Encode(reply)
}

// fileOp carries out a validated operation with this process's permissions.
// Errors name paths, not system call details.
func fileOp(op protocol.FileOp) (protocol.FileResult, error) {
	var res protocol.FileResult
	switch op.Op {
	case protocol.FileList:
		return listDir(op.Path)
	case protocol.FileRead:
		return readChunk(op.Path, op.Offset, op.Length)
	case protocol.FileWrite:
		return res, writeChunk(op)
	case protocol.FileAbort:
		err := os.Remove(protocol.UploadTemp(op.Path, op.UploadID))
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return res, cleanErr(err)
	case protocol.FileMkdir:
		return res, cleanErr(os.Mkdir(op.Path, 0o755))
	case protocol.FileRename:
		if _, err := os.Lstat(op.To); err == nil {
			return res, fmt.Errorf("%s already exists", op.To)
		}
		return res, cleanErr(os.Rename(op.Path, op.To))
	case protocol.FileDelete:
		if _, err := os.Lstat(op.Path); err != nil {
			return res, cleanErr(err)
		}
		return res, cleanErr(os.RemoveAll(op.Path))
	case protocol.FileChmod:
		fi, err := os.Lstat(op.Path)
		if err != nil {
			return res, cleanErr(err)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return res, errors.New("that is a link; change the permissions of what it points to")
		}
		return res, cleanErr(os.Chmod(op.Path, unixMode(op.Mode)))
	}
	return res, fmt.Errorf("unknown file operation %q", op.Op)
}

// cleanErr turns *PathError into "path: reason" without the operation name.
func cleanErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %v", pe.Path, pe.Err)
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return fmt.Errorf("%s: %v", le.Old, le.Err)
	}
	return err
}

// unixMode turns permission bits with setuid, setgid and sticky (as in
// chmod 4755) into an os.FileMode.
func unixMode(m uint32) os.FileMode {
	mode := os.FileMode(m & 0o777)
	if m&0o4000 != 0 {
		mode |= os.ModeSetuid
	}
	if m&0o2000 != 0 {
		mode |= os.ModeSetgid
	}
	if m&0o1000 != 0 {
		mode |= os.ModeSticky
	}
	return mode
}

func octalMode(m os.FileMode) string {
	bits := uint32(m.Perm())
	if m&os.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&os.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&os.ModeSticky != 0 {
		bits |= 0o1000
	}
	return fmt.Sprintf("%04o", bits)
}

func listDir(dir string) (protocol.FileResult, error) {
	var res protocol.FileResult
	f, err := os.Open(dir)
	if err != nil {
		return res, cleanErr(err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.IsDir() {
		return res, fmt.Errorf("%s is not a folder", dir)
	}
	des, err := f.ReadDir(protocol.MaxListed + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return res, cleanErr(err)
	}
	if len(des) > protocol.MaxListed {
		des, res.Truncated = des[:protocol.MaxListed], true
	}
	owners := map[uint32]string{}
	res.Entries = make([]protocol.FileEntry, 0, len(des))
	for _, de := range des {
		fi, err := de.Info()
		if err != nil {
			continue // removed while listing
		}
		e := protocol.FileEntry{Name: de.Name(), Size: fi.Size(), Mode: octalMode(fi.Mode()), ModTime: fi.ModTime().Unix()}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			e.Type = "link"
			e.Target, _ = os.Readlink(filepath.Join(dir, de.Name()))
		case fi.IsDir():
			e.Type = "dir"
		case fi.Mode().IsRegular():
			e.Type = "file"
		default:
			e.Type = "other"
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			name, seen := owners[st.Uid]
			if !seen {
				name = strconv.Itoa(int(st.Uid))
				if u, err := user.LookupId(name); err == nil {
					name = u.Username
				}
				owners[st.Uid] = name
			}
			e.Owner = name
		}
		res.Entries = append(res.Entries, e)
	}
	sort.Slice(res.Entries, func(i, j int) bool {
		a, b := res.Entries[i], res.Entries[j]
		if (a.Type == "dir") != (b.Type == "dir") {
			return a.Type == "dir"
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return res, nil
}

func readChunk(path string, offset int64, length int) (protocol.FileResult, error) {
	var res protocol.FileResult
	// Non-blocking, so a FIFO can't hang the helper; only regular files
	// are read.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return res, cleanErr(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return res, cleanErr(err)
	}
	if !fi.Mode().IsRegular() {
		return res, fmt.Errorf("%s is not a regular file", path)
	}
	res.Size = fi.Size()
	buf := make([]byte, length)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return res, cleanErr(err)
	}
	res.Data = buf[:n]
	res.EOF = offset+int64(n) >= res.Size
	return res, nil
}

// writeChunk adds a chunk to an upload's hidden temporary file; the last
// chunk renames it onto the target, keeping an existing file's mode.
func writeChunk(op protocol.FileOp) error {
	tmp := protocol.UploadTemp(op.Path, op.UploadID)
	if op.Offset == 0 {
		if fi, err := os.Stat(op.Path); err == nil && fi.IsDir() {
			return fmt.Errorf("%s is a folder", op.Path)
		} else if err == nil && !op.Overwrite {
			return fmt.Errorf("%s already exists", op.Path)
		}
	}
	flags := os.O_WRONLY
	if op.Offset == 0 {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, err := os.OpenFile(tmp, flags|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		if op.Offset > 0 && errors.Is(err, fs.ErrNotExist) {
			return errors.New("the upload was lost; start it again")
		}
		return cleanErr(err)
	}
	fail := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return cleanErr(err)
	}
	fi, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if fi.Size() != op.Offset {
		return fail(fmt.Errorf("the upload is at %d bytes, not %d; start it again", fi.Size(), op.Offset))
	}
	if _, err := f.WriteAt(op.Data, op.Offset); err != nil {
		return fail(err)
	}
	if !op.Last {
		return cleanErr(f.Close())
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(op.Path); err == nil {
		if !op.Overwrite {
			return fail(fmt.Errorf("%s already exists", op.Path))
		}
		mode = fi.Mode()
	}
	if err := f.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return cleanErr(err)
	}
	if err := os.Rename(tmp, op.Path); err != nil {
		os.Remove(tmp)
		return cleanErr(err)
	}
	return nil
}
