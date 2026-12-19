package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	s3creds "github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

type destinationInput struct {
	Name      string `json:"name"`
	Endpoint  string `json:"endpoint"`
	Secure    bool   `json:"secure"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
	PathStyle bool   `json:"path_style"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
}

func (in destinationInput) storage() protocol.S3Storage {
	return protocol.S3Storage{
		Endpoint: strings.TrimSpace(in.Endpoint), Secure: in.Secure, Region: strings.TrimSpace(in.Region),
		Bucket: strings.TrimSpace(in.Bucket), Prefix: strings.Trim(strings.TrimSpace(in.Prefix), "/"), PathStyle: in.PathStyle,
		AccessKey: strings.TrimSpace(in.AccessKey), SecretKey: in.SecretKey,
	}
}

// destinationStorage is what a job says about a destination. The secret key
// is added only when the job is sent (prepareBackupJob).
func destinationStorage(d store.Destination) *protocol.S3Storage {
	return &protocol.S3Storage{
		DestinationID: d.ID, Endpoint: d.Endpoint, Secure: d.Secure, Region: d.Region,
		Bucket: d.Bucket, Prefix: d.Prefix, PathStyle: d.PathStyle, AccessKey: d.AccessKey,
	}
}

func (a *API) handleListDestinations(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.ListDestinations(r.Context(), accountID(r))
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (a *API) handleCreateDestination(w http.ResponseWriter, r *http.Request) {
	var in destinationInput
	if !readJSON(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 60 {
		writeError(w, http.StatusBadRequest, "give the storage a name of up to 60 characters")
		return
	}
	st := in.storage()
	if err := st.Validate(true); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	d, err := a.store.CreateDestination(r.Context(), accountID(r), store.Destination{
		Name: name, Endpoint: st.Endpoint, Secure: st.Secure, Region: st.Region, Bucket: st.Bucket,
		Prefix: st.Prefix, PathStyle: st.PathStyle, AccessKey: st.AccessKey,
	}, a.cfg.Secrets.Seal([]byte(st.SecretKey)))
	if errors.Is(err, store.ErrNameTaken) {
		writeError(w, http.StatusConflict, "you already have storage called "+name)
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

func (a *API) handleDeleteDestination(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "storage not found")
		return
	}
	switch err := a.store.DeleteDestination(r.Context(), accountID(r), id); {
	case errors.Is(err, store.ErrInUse):
		writeError(w, http.StatusConflict, "this storage still holds backups or a backup schedule uses it; delete those or change the schedule first")
	case isNotFound(err):
		writeError(w, http.StatusNotFound, "storage not found")
	case err != nil:
		internalError(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleTestDestination checks, from the panel, that a bucket can be
// written, read and cleaned up with the given details. Servers reach it on
// their own, so a server's network may still differ.
func (a *API) handleTestDestination(w http.ResponseWriter, r *http.Request) {
	var in destinationInput
	if !readJSON(w, r, &in) {
		return
	}
	st := in.storage()
	if err := st.Validate(true); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := a.cfg.CheckStorage(ctx, st); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func s3Client(st protocol.S3Storage) (*minio.Client, error) {
	lookup := minio.BucketLookupAuto
	if st.PathStyle {
		lookup = minio.BucketLookupPath
	}
	return minio.New(st.Endpoint, &minio.Options{
		Creds: s3creds.NewStaticV4(st.AccessKey, st.SecretKey, ""), Secure: st.Secure, Region: st.Region, BucketLookup: lookup,
	})
}

// checkStorage does what servers do with a bucket: checks it exists, lists
// it, writes a small object, reads it back and deletes it.
func checkStorage(ctx context.Context, st protocol.S3Storage) error {
	c, err := s3Client(st)
	if err != nil {
		return err
	}
	if ok, err := c.BucketExists(ctx, st.Bucket); err != nil {
		return fmt.Errorf("reaching the bucket failed: %s", minio.ToErrorResponse(err).Message+orErr(err))
	} else if !ok {
		return fmt.Errorf("there is no bucket %s at %s", st.Bucket, st.Endpoint)
	}
	for obj := range c.ListObjects(ctx, st.Bucket, minio.ListObjectsOptions{Prefix: st.Key("", ""), MaxKeys: 1}) {
		if obj.Err != nil {
			return fmt.Errorf("listing the bucket failed (backups are deleted by listing them): %s", minio.ToErrorResponse(obj.Err).Message+orErr(obj.Err))
		}
		break
	}
	suffix := make([]byte, 6)
	rand.Read(suffix)
	key := st.Key(".keel-test-"+hex.EncodeToString(suffix), "check")
	body := []byte("Keel checks that it can use this bucket.\n")
	if _, err := c.PutObject(ctx, st.Bucket, key, bytes.NewReader(body), int64(len(body)), minio.PutObjectOptions{}); err != nil {
		return fmt.Errorf("writing a test file failed: %s", minio.ToErrorResponse(err).Message+orErr(err))
	}
	obj, err := c.GetObject(ctx, st.Bucket, key, minio.GetObjectOptions{})
	if err == nil {
		var got []byte
		got, err = io.ReadAll(obj)
		obj.Close()
		if err == nil && !bytes.Equal(got, body) {
			err = errors.New("the file read back differs")
		}
	}
	if rmErr := c.RemoveObject(ctx, st.Bucket, key, minio.RemoveObjectOptions{}); rmErr != nil && err == nil {
		err = fmt.Errorf("deleting the test file failed: %w", rmErr)
	}
	if err != nil {
		return fmt.Errorf("reading the test file back failed: %w", err)
	}
	return nil
}

// deleteFromStorage removes the objects under one backup's location, which
// ends in the backup's own folder name, so nothing else can match.
func deleteFromStorage(ctx context.Context, st protocol.S3Storage, location string) error {
	if _, _, err := protocol.ParseBackupLocation(location); err != nil {
		return err
	}
	c, err := s3Client(st)
	if err != nil {
		return err
	}
	for obj := range c.ListObjects(ctx, st.Bucket, minio.ListObjectsOptions{Prefix: st.Key(location, ""), Recursive: true}) {
		if obj.Err != nil {
			return obj.Err
		}
		if err := c.RemoveObject(ctx, st.Bucket, obj.Key, minio.RemoveObjectOptions{}); err != nil {
			return err
		}
	}
	return nil
}

// destinationWithSecret is a destination with its secret key, for the panel's
// own use of the bucket.
func (a *API) destinationWithSecret(ctx context.Context, userID, id int64) (protocol.S3Storage, error) {
	d, err := a.store.GetDestination(ctx, userID, id)
	if err != nil {
		return protocol.S3Storage{}, err
	}
	sealed, err := a.store.DestinationSecret(ctx, id)
	if err != nil {
		return protocol.S3Storage{}, err
	}
	secret, err := a.cfg.Secrets.Open(sealed)
	if err != nil {
		return protocol.S3Storage{}, err
	}
	st := *destinationStorage(d)
	st.SecretKey = string(secret)
	return st, nil
}

func (a *API) handleListDestinationBackups(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "storage not found")
		return
	}
	ctx, userID := r.Context(), accountID(r)
	if _, err := a.store.GetDestination(ctx, userID, id); isNotFound(err) {
		writeError(w, http.StatusNotFound, "storage not found")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	backups, err := a.store.ListDestinationBackups(ctx, userID, id, 500)
	if err != nil {
		internalError(w, err)
		return
	}
	mine, err := a.memberServers(r)
	if err != nil {
		internalError(w, err)
		return
	}
	if mine != nil {
		backups = slices.DeleteFunc(backups, func(b store.Backup) bool { return b.ServerID == nil || !mine[*b.ServerID] })
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": backups})
}

func orErr(err error) string {
	if minio.ToErrorResponse(err).Message != "" {
		return ""
	}
	return err.Error()
}

// prepareBackupJob adds the destination's secret key to a backup job's
// storage when the job is sent, so it never sits in the jobs table.
func (a *API) prepareBackupJob(ctx context.Context, job store.Job) (json.RawMessage, error) {
	var params map[string]json.RawMessage
	if err := json.Unmarshal(job.Params, &params); err != nil {
		return nil, err
	}
	if job.Action == protocol.ActionBackupRestore {
		if err := a.prepareRestore(ctx, params); err != nil {
			return nil, err
		}
	}
	raw, ok := params["storage"]
	if !ok {
		return json.Marshal(params)
	}
	var st protocol.S3Storage
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	sealed, err := a.store.DestinationSecret(ctx, st.DestinationID)
	if err != nil {
		return nil, fmt.Errorf("the backup's storage: %w", err)
	}
	secret, err := a.cfg.Secrets.Open(sealed)
	if err != nil {
		return nil, err
	}
	st.SecretKey = string(secret)
	if params["storage"], err = json.Marshal(st); err != nil {
		return nil, err
	}
	return json.Marshal(params)
}

// backupStorage is the storage of an existing backup, for its delete and
// restore jobs.
func (a *API) backupStorage(ctx context.Context, userID int64, b store.Backup) (*protocol.S3Storage, error) {
	if b.DestinationID == nil {
		return nil, nil
	}
	d, err := a.store.GetDestination(ctx, userID, *b.DestinationID)
	if err != nil {
		return nil, err
	}
	return destinationStorage(d), nil
}
