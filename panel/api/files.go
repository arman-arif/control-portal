package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// The file manager: every request becomes one or more direct files.op jobs.
// A request names its scope with ?site_id= (the site's home, as its user)
// or ?root=1 (the whole server, needs root tools). Contents never reach
// the job history: changes are recorded by path.

const (
	maxEditFile = 1 << 20   // text files the browser may edit
	maxUpload   = 512 << 20 // per uploaded file
)

type fileScope struct {
	site   *protocol.Site
	siteID int64
}

func (fs fileScope) ref() store.JobRef {
	if fs.site == nil {
		return store.JobRef{}
	}
	return store.SiteRef(fs.siteID)
}

// scopeFromQuery reads the scope of a file request.
func (a *API) scopeFromQuery(w http.ResponseWriter, r *http.Request, sv store.Server) (fileScope, bool) {
	q := r.URL.Query()
	if idText := q.Get("site_id"); idText != "" {
		id, err := strconv.ParseInt(idText, 10, 64)
		site, gerr := a.store.GetSite(r.Context(), accountID(r), id)
		if err != nil || isNotFound(gerr) || gerr == nil && site.ServerID != sv.ID {
			writeError(w, http.StatusNotFound, "site not found on this server")
			return fileScope{}, false
		} else if gerr != nil {
			internalError(w, gerr)
			return fileScope{}, false
		}
		if site.Status == store.SiteDeleting {
			writeError(w, http.StatusConflict, "this site is being deleted")
			return fileScope{}, false
		}
		p := a.siteParams(site)
		return fileScope{site: &p, siteID: site.ID}, true
	}
	if q.Get("root") == "1" {
		if !sv.RootTools {
			writeError(w, http.StatusForbidden, "browsing the whole server needs root tools; turn them on in the server's Overview")
			return fileScope{}, false
		}
		return fileScope{}, true
	}
	writeError(w, http.StatusBadRequest, "choose a site (site_id) or the whole server (root=1)")
	return fileScope{}, false
}

// fileOp sends one operation and decodes its result.
func (a *API) fileOp(ctx context.Context, serverID int64, op protocol.FileOp) (protocol.FileResult, error) {
	var res protocol.FileResult
	if err := op.Validate(); err != nil {
		return res, &apiError{http.StatusBadRequest, err.Error()}
	}
	jr, err := a.runToolJob(ctx, serverID, protocol.Job{Action: protocol.ActionFilesOp, Params: mustJSON(op)})
	if err != nil {
		return res, err
	}
	if err := json.Unmarshal(jr.Result, &res); err != nil {
		return res, err
	}
	return res, nil
}

// recordFileChange puts a change in the server's job history, by path only.
func (a *API) recordFileChange(r *http.Request, serverID int64, scope fileScope, params map[string]any, err error) {
	if err != nil && !isAgentRefusal(err) {
		return // the change never reached the server
	}
	if scope.site != nil {
		params["user"] = scope.site.SystemUser
	} else {
		params["user"] = "root"
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if rerr := a.store.RecordJob(r.Context(), accountID(r), serverID, scope.ref(), protocol.ActionFilesOp, mustJSON(params), err == nil, msg); rerr != nil {
		log.Printf("recording file change on server %d: %v", serverID, rerr)
	}
}

func newUploadID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// fileRequest loads the server and scope of a file request, and the path,
// defaulting to the top of the scope.
func (a *API) fileRequest(w http.ResponseWriter, r *http.Request) (store.Server, fileScope, string, bool) {
	// The whole server is for admins; a site's files are for its route's role.
	if r.URL.Query().Get("root") == "1" && !a.allow(w, r, capServer) {
		return store.Server{}, fileScope{}, "", false
	}
	sv, ok := a.linkedServer(w, r)
	if !ok {
		return sv, fileScope{}, "", false
	}
	scope, ok := a.scopeFromQuery(w, r, sv)
	if !ok {
		return sv, scope, "", false
	}
	p := r.URL.Query().Get("path")
	if p == "" {
		p = protocol.FileBase(scope.site)
	}
	return sv, scope, p, true
}

func (a *API) handleListFiles(w http.ResponseWriter, r *http.Request) {
	sv, scope, p, ok := a.fileRequest(w, r)
	if !ok {
		return
	}
	op := protocol.FileOp{Site: scope.site, Op: protocol.FileList, Path: p}
	res, err := a.fileOp(r.Context(), sv.ID, op)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	clean, _ := protocol.CleanFilePath(protocol.FileBase(scope.site), p)
	writeJSON(w, http.StatusOK, map[string]any{"base": protocol.FileBase(scope.site), "path": clean, "entries": res.Entries, "truncated": res.Truncated})
}

// readWhole reads a file of at most limit bytes in chunks.
func (a *API) readWhole(ctx context.Context, serverID int64, scope fileScope, p string, limit int64) ([]byte, error) {
	var data []byte
	for {
		res, err := a.fileOp(ctx, serverID, protocol.FileOp{Site: scope.site, Op: protocol.FileRead, Path: p, Offset: int64(len(data)), Length: protocol.MaxFileChunk})
		if err != nil {
			return nil, err
		}
		if res.Size > limit {
			return nil, &apiError{http.StatusUnprocessableEntity, fmt.Sprintf("the file is %d bytes; only files up to %d bytes open here, so download it instead", res.Size, limit)}
		}
		data = append(data, res.Data...)
		if res.EOF || len(res.Data) == 0 {
			return data, nil
		}
	}
}

func (a *API) handleReadFile(w http.ResponseWriter, r *http.Request) {
	sv, scope, p, ok := a.fileRequest(w, r)
	if !ok {
		return
	}
	data, err := a.readWhole(r.Context(), sv.ID, scope, p, maxEditFile)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		writeError(w, http.StatusUnprocessableEntity, "this is not a text file; download it instead")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"path": p, "content": string(data)})
}

// writeFile uploads data from src in chunks to a hidden temporary file that
// becomes path with the last chunk. It returns the bytes written.
func (a *API) writeFile(ctx context.Context, serverID int64, scope fileScope, p string, src io.Reader, overwrite bool) (int64, error) {
	id := newUploadID()
	abort := func() {
		a.fileOp(context.WithoutCancel(ctx), serverID, protocol.FileOp{Site: scope.site, Op: protocol.FileAbort, Path: p, UploadID: id})
	}
	read := func() ([]byte, error) {
		buf := make([]byte, protocol.MaxFileChunk)
		n, err := io.ReadFull(src, buf)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return buf[:n], nil
		}
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, &apiError{http.StatusRequestEntityTooLarge, fmt.Sprintf("files are uploaded up to %d MB", maxUpload>>20)}
		}
		if err != nil {
			return nil, &apiError{http.StatusBadRequest, "the upload was cut off"}
		}
		return buf, nil
	}
	// One chunk is read ahead, so the agent learns which one is last.
	cur, err := read()
	var offset int64
	for err == nil {
		var next []byte
		if next, err = read(); err != nil {
			break
		}
		last := len(next) == 0
		if err = a.writeChunk(ctx, serverID, scope, p, id, offset, cur, last, overwrite); err != nil {
			break
		}
		offset += int64(len(cur))
		if last {
			return offset, nil
		}
		cur = next
	}
	if offset > 0 || !isAgentRefusal(err) {
		abort()
	}
	return offset, err
}

func (a *API) writeChunk(ctx context.Context, serverID int64, scope fileScope, p, id string, offset int64, data []byte, last, overwrite bool) error {
	_, err := a.fileOp(ctx, serverID, protocol.FileOp{Site: scope.site, Op: protocol.FileWrite, Path: p, UploadID: id,
		Offset: offset, Data: data, Last: last, Overwrite: overwrite})
	return err
}

// isAgentRefusal reports whether the agent turned an operation down, so it
// left nothing behind for the first chunk.
func isAgentRefusal(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.status == http.StatusUnprocessableEntity
}

func (a *API) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	sv, scope, p, ok := a.fileRequest(w, r)
	if !ok {
		return
	}
	var in struct {
		Content string `json:"content"`
		Create  bool   `json:"create"` // a new file: don't replace one that exists
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2*maxEditFile)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(in.Content) > maxEditFile {
		writeError(w, http.StatusRequestEntityTooLarge, "text files are saved up to 1 MB here")
		return
	}
	n, err := a.writeFile(r.Context(), sv.ID, scope, p, strings.NewReader(in.Content), !in.Create)
	a.recordFileChange(r, sv.ID, scope, map[string]any{"op": "save", "path": p, "size": n}, err)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	sv, scope, p, ok := a.fileRequest(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	n, err := a.writeFile(r.Context(), sv.ID, scope, p, r.Body, r.URL.Query().Get("overwrite") == "1")
	a.recordFileChange(r, sv.ID, scope, map[string]any{"op": "upload", "path": p, "size": n}, err)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDownloadFile streams a file to the browser chunk by chunk, up to the
// size it had when the download started.
func (a *API) handleDownloadFile(w http.ResponseWriter, r *http.Request) {
	sv, scope, p, ok := a.fileRequest(w, r)
	if !ok {
		return
	}
	read := func(offset int64) (protocol.FileResult, error) {
		return a.fileOp(r.Context(), sv.ID, protocol.FileOp{Site: scope.site, Op: protocol.FileRead, Path: p, Offset: offset, Length: protocol.MaxFileChunk})
	}
	res, err := read(0)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	size := res.Size
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p)}))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	var sent int64
	for {
		data := res.Data
		if sent+int64(len(data)) > size {
			data = data[:size-sent]
		}
		if _, err := w.Write(data); err != nil {
			return
		}
		sent += int64(len(data))
		if sent >= size || res.EOF || len(res.Data) == 0 {
			break
		}
		if res, err = read(sent); err != nil {
			log.Printf("download of %s from server %d stopped at %d bytes: %v", p, sv.ID, sent, err)
			panic(http.ErrAbortHandler) // the browser sees a broken download, not a short file
		}
	}
	if sent < size {
		// The file shrank while it was read.
		panic(http.ErrAbortHandler)
	}
}

// handleFileOp makes folders, renames, deletes and changes permissions.
func (a *API) handleFileOp(w http.ResponseWriter, r *http.Request) {
	sv, scope, _, ok := a.fileRequest(w, r)
	if !ok {
		return
	}
	var in struct {
		Op   string `json:"op"`
		Path string `json:"path"`
		To   string `json:"to"`
		Mode string `json:"mode"` // octal, such as 755
	}
	if !readJSON(w, r, &in) {
		return
	}
	op := protocol.FileOp{Site: scope.site, Op: in.Op, Path: in.Path, To: in.To}
	switch in.Op {
	case protocol.FileMkdir, protocol.FileRename, protocol.FileDelete:
	case protocol.FileChmod:
		m, err := strconv.ParseUint(in.Mode, 8, 32)
		if err != nil || m > 0o7777 {
			writeError(w, http.StatusBadRequest, "the mode is octal, such as 644 or 755")
			return
		}
		op.Mode = uint32(m)
	default:
		writeError(w, http.StatusBadRequest, "the operation must be mkdir, rename, delete or chmod")
		return
	}
	_, err := a.fileOp(r.Context(), sv.ID, op)
	params := map[string]any{"op": in.Op, "path": op.Path}
	if in.To != "" {
		params["to"] = op.To
	}
	if in.Op == protocol.FileChmod {
		params["mode"] = fmt.Sprintf("%04o", op.Mode)
	}
	a.recordFileChange(r, sv.ID, scope, params, err)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
