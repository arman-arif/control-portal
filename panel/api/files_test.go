package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
	"github.com/coder/websocket"
)

// fakeFiles answers files.op jobs from an in-memory tree.
type fakeFiles struct {
	mu      sync.Mutex
	files   map[string][]byte
	modes   map[string]uint32
	uploads map[string][]byte
	ops     []protocol.FileOp
}

func (f *fakeFiles) serve(t *testing.T, agent *fakeAgent) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	agent.conn.SetReadLimit(1 << 20) // as the real agent
	go func() {
		for {
			_, data, err := agent.conn.Read(ctx)
			if err != nil {
				return
			}
			var env protocol.Envelope
			var job protocol.Job
			json.Unmarshal(data, &env)
			json.Unmarshal(env.Data, &job)
			var op protocol.FileOp
			json.Unmarshal(job.Params, &op)
			res, err := f.do(op)
			reply := protocol.JobResult{OK: err == nil}
			if err != nil {
				reply.Error = err.Error()
			} else {
				reply.Result, _ = json.Marshal(res)
			}
			b, _ := protocol.Encode(protocol.TypeJobResult, env.ID, reply)
			agent.conn.Write(ctx, websocket.MessageText, b)
		}
	}()
}

func (f *fakeFiles) do(op protocol.FileOp) (protocol.FileResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, op)
	var res protocol.FileResult
	switch op.Op {
	case protocol.FileList:
		for p, b := range f.files {
			if path.Dir(p) == op.Path {
				res.Entries = append(res.Entries, protocol.FileEntry{Name: path.Base(p), Type: "file", Size: int64(len(b))})
			}
		}
		sort.Slice(res.Entries, func(i, j int) bool { return res.Entries[i].Name < res.Entries[j].Name })
	case protocol.FileRead:
		b, ok := f.files[op.Path]
		if !ok {
			return res, fmt.Errorf("%s: no such file or directory", op.Path)
		}
		res.Size = int64(len(b))
		end := min(op.Offset+int64(op.Length), res.Size)
		res.Data, res.EOF = b[op.Offset:end], end == res.Size
	case protocol.FileWrite:
		if _, ok := f.files[op.Path]; ok && op.Offset == 0 && !op.Overwrite {
			return res, fmt.Errorf("%s already exists", op.Path)
		}
		if int64(len(f.uploads[op.UploadID])) != op.Offset {
			return res, fmt.Errorf("upload at the wrong offset")
		}
		f.uploads[op.UploadID] = append(f.uploads[op.UploadID], op.Data...)
		if op.Last {
			f.files[op.Path] = f.uploads[op.UploadID]
			delete(f.uploads, op.UploadID)
		}
	case protocol.FileAbort:
		delete(f.uploads, op.UploadID)
	case protocol.FileRename:
		f.files[op.To] = f.files[op.Path]
		delete(f.files, op.Path)
	case protocol.FileDelete:
		delete(f.files, op.Path)
	case protocol.FileChmod:
		f.modes[op.Path] = op.Mode
	}
	return res, nil
}

func (f *fakeFiles) lastOp() protocol.FileOp {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ops[len(f.ops)-1]
}

func TestFileManager(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	serverID := created.Server.ID
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	var made struct {
		Site siteView `json:"site"`
	}
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", serverID), map[string]any{"domain": "example.com", "php_version": "8.3"}, &made)
	site := made.Site
	id, _ := agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true})

	home := "/home/k_example_com"
	fake := &fakeFiles{files: map[string][]byte{home + "/example.com/index.php": []byte("<?php echo 1;")}, modes: map[string]uint32{}, uploads: map[string][]byte{}}
	fake.serve(t, agent)
	base := fmt.Sprintf("/api/servers/%d/files", serverID)
	scope := fmt.Sprintf("?site_id=%d", site.ID)
	raw := func(method, url string, body []byte) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+url, bytes.NewReader(body))
		req.Header.Set("X-Keel-Request", "1")
		resp, err := c.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}

	// The scope is a site of this server, or root with root tools.
	for url, want := range map[string]int{
		base:                                   400,
		base + "?root=1":                       403,
		base + "?site_id=999":                  404,
		base + scope + "&path=/etc":            400,
		base + scope + "&path=" + home + "/..": 400,
	} {
		if code := c.do("GET", url, nil, nil); code != want {
			t.Errorf("GET %s = %d, want %d", url, code, want)
		}
	}
	var list struct {
		Base    string               `json:"base"`
		Path    string               `json:"path"`
		Entries []protocol.FileEntry `json:"entries"`
	}
	if code := c.do("GET", base+scope+"&path="+home+"/example.com/", nil, &list); code != 200 || list.Base != home || list.Path != home+"/example.com" || len(list.Entries) != 1 {
		t.Fatalf("list = %d %+v", code, list)
	}
	if op := fake.lastOp(); op.Site == nil || op.Site.SystemUser != "k_example_com" {
		t.Fatalf("list ran as %+v", op.Site)
	}

	// Uploads go in 512 KiB chunks, the last one marked; downloads stream
	// the chunks back.
	big := bytes.Repeat([]byte("0123456789abcdef"), (protocol.MaxFileChunk*2+1000)/16)
	file := home + "/example.com/big.bin"
	if resp, b := raw("POST", base+"/upload"+scope+"&path="+file, big); resp.StatusCode != 204 {
		t.Fatalf("upload = %d %s", resp.StatusCode, b)
	}
	var writes []protocol.FileOp
	for _, op := range fake.ops {
		if op.Op == protocol.FileWrite {
			writes = append(writes, op)
		}
	}
	if len(writes) != 3 || writes[1].Offset != protocol.MaxFileChunk || writes[1].Last || !writes[2].Last || writes[0].UploadID != writes[2].UploadID {
		t.Fatalf("%d writes", len(writes))
	}
	if resp, _ := raw("POST", base+"/upload"+scope+"&path="+file, []byte("x")); resp.StatusCode != 422 {
		t.Fatalf("upload over a file without overwrite = %d", resp.StatusCode)
	}
	resp, b := raw("GET", base+"/download"+scope+"&path="+file, nil)
	if resp.StatusCode != 200 || !bytes.Equal(b, big) || resp.Header.Get("Content-Disposition") != `attachment; filename=big.bin` {
		t.Fatalf("download = %d, %d bytes, %q", resp.StatusCode, len(b), resp.Header.Get("Content-Disposition"))
	}
	if resp, b := raw("POST", base+"/upload"+scope+"&path="+home+"/empty.txt", nil); resp.StatusCode != 204 {
		t.Fatalf("empty upload = %d %s", resp.StatusCode, b)
	}
	if op := fake.lastOp(); op.Op != protocol.FileWrite || !op.Last || op.Offset != 0 || len(op.Data) != 0 {
		t.Fatalf("empty upload sent %+v", op)
	}

	// Text files open and save; big or binary ones don't open.
	var content struct {
		Content string `json:"content"`
	}
	if code := c.do("GET", base+"/content"+scope+"&path="+home+"/example.com/index.php", nil, &content); code != 200 || content.Content != "<?php echo 1;" {
		t.Fatalf("read = %d %q", code, content.Content)
	}
	if code := c.do("GET", base+"/content"+scope+"&path="+file, nil, nil); code != 422 {
		t.Fatalf("read big = %d", code)
	}
	fake.files[home+"/bin"] = []byte{0xff, 0xfe, 0}
	if code := c.do("GET", base+"/content"+scope+"&path="+home+"/bin", nil, nil); code != 422 {
		t.Fatalf("read binary = %d", code)
	}
	env := home + "/example.com/.env"
	if code := c.do("PUT", base+"/content"+scope+"&path="+env, map[string]any{"content": "APP_KEY=secret-value\n"}, nil); code != 204 || string(fake.files[env]) != "APP_KEY=secret-value\n" {
		t.Fatalf("save = %d", code)
	}
	if code := c.do("PUT", base+"/content"+scope+"&path="+env, map[string]any{"content": "x", "create": true}, nil); code != 422 {
		t.Fatalf("create over an existing file = %d", code)
	}

	// Folders, renames, permissions and deletes.
	op := func(body map[string]string) int { return c.do("POST", base+"/op"+scope, body, nil) }
	if code := op(map[string]string{"op": "chmod", "path": env, "mode": "640"}); code != 204 || fake.modes[env] != 0o640 {
		t.Fatalf("chmod = %d %o", code, fake.modes[env])
	}
	for _, bad := range []map[string]string{
		{"op": "chmod", "path": env, "mode": "rwx"},
		{"op": "exec", "path": env},
		{"op": "rename", "path": env, "to": "/etc/passwd"},
		{"op": "delete", "path": home},
	} {
		if code := op(bad); code != 400 {
			t.Errorf("%v = %d", bad, code)
		}
	}
	if code := op(map[string]string{"op": "rename", "path": env, "to": home + "/env.bak"}); code != 204 || fake.files[home+"/env.bak"] == nil {
		t.Fatalf("rename = %d", code)
	}
	if code := op(map[string]string{"op": "delete", "path": home + "/env.bak"}); code != 204 {
		t.Fatalf("delete = %d", code)
	}

	// Root needs root tools, then works anywhere.
	c.do("PUT", fmt.Sprintf("/api/servers/%d/root-tools", serverID), map[string]any{"enabled": true, "confirm": "Web 1"}, nil)
	if code := c.do("GET", base+"?root=1&path=/etc", nil, nil); code != 200 || fake.lastOp().Site != nil {
		t.Fatalf("root list = %d", code)
	}

	// The history has paths, never contents.
	var history []store.Job
	c.do("GET", fmt.Sprintf("/api/servers/%d/jobs", serverID), nil, &history)
	seen := map[string]bool{}
	for _, j := range history {
		if j.Action != protocol.ActionFilesOp {
			continue
		}
		var p map[string]any
		json.Unmarshal(j.Params, &p)
		seen[fmt.Sprint(p["op"])] = true
		if strings.Contains(string(j.Params), "secret-value") || strings.Contains(string(j.Params), "0123456789abcdef0123") {
			t.Errorf("history has contents: %s", j.Params)
		}
	}
	for _, want := range []string{"upload", "save", "chmod", "rename", "delete"} {
		if !seen[want] {
			t.Errorf("%s not in history", want)
		}
	}
}
