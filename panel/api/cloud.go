package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/arman-arif/control-portal/panel/cloud"
	"github.com/arman-arif/control-portal/panel/store"
)

// Cloud accounts are an account's API credentials at a cloud provider. With
// one, Add server can create the machine too: it boots with cloud-init user
// data that runs Keel's install command, so it links itself.

type cloudProviderView struct {
	ID     string        `json:"id"`
	Title  string        `json:"title"`
	Fields []cloud.Field `json:"fields"`
}

type cloudAccountView struct {
	store.CloudAccount
	ProviderTitle string `json:"provider_title"`
}

func (a *API) cloudAccountView(c store.CloudAccount) cloudAccountView {
	v := cloudAccountView{CloudAccount: c, ProviderTitle: c.Provider}
	if p, ok := a.cloud.Provider(c.Provider); ok {
		v.ProviderTitle = p.Title()
	}
	return v
}

func (a *API) handleListCloudAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := a.store.ListCloudAccounts(r.Context(), accountID(r))
	if err != nil {
		internalError(w, err)
		return
	}
	views := make([]cloudAccountView, len(accounts))
	for i, c := range accounts {
		views[i] = a.cloudAccountView(c)
	}
	providers := []cloudProviderView{}
	for _, name := range a.cloud.Names() {
		p, _ := a.cloud.Provider(name)
		providers = append(providers, cloudProviderView{ID: name, Title: p.Title(), Fields: p.Fields()})
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": views, "providers": providers})
}

// writeCloudError answers for a failed call to a provider.
func writeCloudError(w http.ResponseWriter, title string, err error) {
	var apiErr *cloud.APIError
	if errors.As(err, &apiErr) {
		status := http.StatusBadGateway
		if apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden {
			status = http.StatusBadRequest
		}
		writeError(w, status, title+" answered: "+apiErr.Message)
		return
	}
	log.Printf("%s: %v", title, err)
	writeError(w, http.StatusBadGateway, "could not reach "+title+": "+err.Error())
}

func (a *API) handleCreateCloudAccount(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider    string            `json:"provider"`
		Name        string            `json:"name"`
		Credentials map[string]string `json:"credentials"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	p, ok := a.cloud.Provider(in.Provider)
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown cloud provider")
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = p.Title()
	}
	if utf8.RuneCountInString(name) > 60 {
		writeError(w, http.StatusBadRequest, "the name is at most 60 characters")
		return
	}
	// Only the fields the provider asks for are kept.
	creds := cloud.Credentials{}
	for _, f := range p.Fields() {
		v := strings.TrimSpace(in.Credentials[f.Name])
		if v == "" || len(v) > 500 || strings.ContainsAny(v, "\r\n") {
			writeError(w, http.StatusBadRequest, "fill in "+f.Label)
			return
		}
		creds[f.Name] = v
	}
	if err := p.Check(r.Context(), creds); err != nil {
		writeCloudError(w, p.Title(), err)
		return
	}
	raw, _ := json.Marshal(creds)
	account, err := a.store.CreateCloudAccount(r.Context(), accountID(r), in.Provider, name, a.cfg.Secrets.Seal(raw))
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a.cloudAccountView(account))
}

// cloudAccount loads an account's provider and credentials.
func (a *API) cloudAccount(ctx context.Context, userID, id int64) (store.CloudAccount, cloud.Provider, cloud.Credentials, error) {
	account, err := a.store.GetCloudAccount(ctx, userID, id)
	if err != nil {
		return account, nil, nil, err
	}
	p, ok := a.cloud.Provider(account.Provider)
	if !ok {
		return account, nil, nil, errors.New("this Keel no longer knows the provider " + account.Provider)
	}
	raw, err := a.cfg.Secrets.Open(account.Credentials)
	if err != nil {
		return account, nil, nil, err
	}
	creds := cloud.Credentials{}
	if err := json.Unmarshal(raw, &creds); err != nil {
		return account, nil, nil, err
	}
	return account, p, creds, nil
}

func (a *API) cloudAccountFromPath(w http.ResponseWriter, r *http.Request) (store.CloudAccount, cloud.Provider, cloud.Credentials, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "cloud account not found")
		return store.CloudAccount{}, nil, nil, false
	}
	account, p, creds, err := a.cloudAccount(r.Context(), accountID(r), id)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "cloud account not found")
		return account, nil, nil, false
	} else if err != nil {
		internalError(w, err)
		return account, nil, nil, false
	}
	return account, p, creds, true
}

func (a *API) handleDeleteCloudAccount(w http.ResponseWriter, r *http.Request) {
	account, _, _, ok := a.cloudAccountFromPath(w, r)
	if !ok {
		return
	}
	// Its servers stay, in Keel and at the provider; Keel just can't
	// destroy them there any more.
	if err := a.store.DeleteCloudAccount(r.Context(), accountID(r), account.ID); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleCloudOptions(w http.ResponseWriter, r *http.Request) {
	_, p, creds, ok := a.cloudAccountFromPath(w, r)
	if !ok {
		return
	}
	opts, err := p.Options(r.Context(), creds)
	if err != nil {
		writeCloudError(w, p.Title(), err)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=60")
	writeJSON(w, http.StatusOK, opts)
}

// cloudServerInput is the "cloud" part of a create-server request.
type cloudServerInput struct {
	AccountID int64  `json:"account_id"`
	Region    string `json:"region"`
	Size      string `json:"size"`
	Image     string `json:"image"`
}

// panelReachable explains why a new server somewhere else could not reach
// this panel, or returns "".
func (a *API) panelReachable() string {
	u, err := url.Parse(a.cfg.PublicURL)
	if err != nil || u.Hostname() == "" {
		return "this panel's public address is not set"
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); host == "localhost" || strings.HasSuffix(host, ".localhost") || (ip != nil && ip.IsLoopback()) {
		return "this panel's public address is " + a.cfg.PublicURL + ", which a server elsewhere can't reach; set KEEL_PUBLIC_URL to an address it can"
	}
	return ""
}

// createCloudServer makes the machine for a server row that already has its
// install token. On failure nothing is left at the provider that Keel
// knows of, and the caller removes the row.
func (a *API) createCloudServer(ctx context.Context, userID int64, sv store.Server, in cloudServerInput, token string) (cloud.Instance, int, string) {
	account, p, creds, err := a.cloudAccount(ctx, userID, in.AccountID)
	if isNotFound(err) {
		return cloud.Instance{}, http.StatusBadRequest, "pick a cloud account"
	} else if err != nil {
		log.Printf("internal error: %v", err)
		return cloud.Instance{}, http.StatusInternalServerError, "internal error"
	}
	if msg := a.panelReachable(); msg != "" {
		return cloud.Instance{}, http.StatusConflict, msg
	}
	// Only what the provider offers now, so nothing unchecked reaches its API.
	opts, err := p.Options(ctx, creds)
	if err != nil {
		return cloud.Instance{}, http.StatusBadGateway, p.Title() + " did not list its options: " + err.Error()
	}
	size := slices.IndexFunc(opts.Sizes, func(s cloud.Size) bool { return s.ID == in.Size })
	switch {
	case !slices.ContainsFunc(opts.Regions, func(x cloud.Region) bool { return x.ID == in.Region }):
		return cloud.Instance{}, http.StatusBadRequest, "pick a region " + p.Title() + " offers"
	case size < 0 || len(opts.Sizes[size].Regions) > 0 && !slices.Contains(opts.Sizes[size].Regions, in.Region):
		return cloud.Instance{}, http.StatusBadRequest, "pick a size " + p.Title() + " offers in that region"
	case !slices.ContainsFunc(opts.Images, func(x cloud.Image) bool { return x.ID == in.Image }):
		return cloud.Instance{}, http.StatusBadRequest, "pick one of the systems Keel manages"
	}
	// cloud-init runs this as root on first boot.
	userData := "#!/bin/bash\n# Installs the Keel agent and links this server to its panel.\ncurl -fsSL " + a.cfg.PublicURL + "/install.sh | bash -s -- " + token + "\n"
	inst, err := p.Create(ctx, creds, cloud.CreateRequest{Name: cloud.HostName(sv.Name), Region: in.Region, Size: in.Size, Image: in.Image, UserData: userData})
	if err != nil {
		var apiErr *cloud.APIError
		if errors.As(err, &apiErr) {
			return cloud.Instance{}, http.StatusBadGateway, p.Title() + " did not create the server: " + apiErr.Message
		}
		return cloud.Instance{}, http.StatusBadGateway, "could not reach " + p.Title() + ": " + err.Error()
	}
	if err := a.store.SetServerCloud(ctx, sv.ID, account.ID, account.Provider, inst.ID, in.Region, in.Size); err != nil {
		// The machine exists but Keel can't remember it: take it down again.
		log.Printf("recording cloud server %s: %v", inst.ID, err)
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if derr := p.Destroy(dctx, creds, inst.ID); derr != nil {
			log.Printf("destroying cloud server %s after a failed create: %v", inst.ID, derr)
			return cloud.Instance{}, http.StatusInternalServerError, "the server was created at " + p.Title() + " (id " + inst.ID + ") but Keel could not record it; delete it there"
		}
		return cloud.Instance{}, http.StatusInternalServerError, "internal error"
	}
	return inst, 0, ""
}

// handleServerCloud reports what the provider says about a server Keel
// created there, for the page shown while it boots.
func (a *API) handleServerCloud(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	if sv.CloudID == "" || sv.CloudAccountID == nil {
		writeError(w, http.StatusNotFound, "Keel has no cloud account for this server")
		return
	}
	_, p, creds, err := a.cloudAccount(r.Context(), accountID(r), *sv.CloudAccountID)
	if err != nil {
		internalError(w, err)
		return
	}
	inst, err := p.Get(r.Context(), creds, sv.CloudID)
	if err != nil {
		writeCloudError(w, p.Title(), err)
		return
	}
	writeJSON(w, http.StatusOK, inst)
}

// destroyCloudServer deletes the machine of a server at its provider.
func (a *API) destroyCloudServer(ctx context.Context, userID int64, sv store.Server) (int, string) {
	if sv.CloudID == "" {
		return http.StatusBadRequest, "Keel did not create this server, so it can't destroy it; delete it at your provider"
	}
	if sv.CloudAccountID == nil {
		return http.StatusConflict, "the cloud account this server was created with is no longer in Keel; destroy the server at the provider"
	}
	_, p, creds, err := a.cloudAccount(ctx, userID, *sv.CloudAccountID)
	if err != nil {
		log.Printf("internal error: %v", err)
		return http.StatusInternalServerError, "internal error"
	}
	if err := p.Destroy(ctx, creds, sv.CloudID); err != nil {
		var apiErr *cloud.APIError
		if errors.As(err, &apiErr) {
			return http.StatusBadGateway, p.Title() + " did not destroy the server, so it is still in Keel too: " + apiErr.Message
		}
		return http.StatusBadGateway, "could not reach " + p.Title() + ", so nothing was deleted: " + err.Error()
	}
	return 0, ""
}
