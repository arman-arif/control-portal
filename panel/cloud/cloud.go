// Package cloud creates and destroys servers at cloud providers, for an
// account that saved API credentials. A new server installs the Keel agent
// on first boot through cloud-init user data.
package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Credentials are what a provider's API needs, by field name.
type Credentials map[string]string

// Field is one credential the account types in.
type Field struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Secret bool   `json:"secret"`
	Help   string `json:"help,omitempty"`
}

type Region struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Size is a server type on offer. Regions is where it can be had; empty
// means everywhere.
type Size struct {
	ID           string   `json:"id"`
	VCPUs        int      `json:"vcpus"`
	MemoryMB     int      `json:"memory_mb"`
	DiskGB       int      `json:"disk_gb"`
	PriceMonthly float64  `json:"price_monthly"` // in the provider's currency; 0 when unknown
	Currency     string   `json:"currency"`
	Regions      []string `json:"regions"`
}

type Image struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Options is what a create-server form offers.
type Options struct {
	Regions []Region `json:"regions"`
	Sizes   []Size   `json:"sizes"`
	Images  []Image  `json:"images"`
}

// Instance states.
const (
	StatusProvisioning = "provisioning"
	StatusRunning      = "running"
	StatusOff          = "off"
	StatusGone         = "gone"
)

// Instance is a server at the provider.
type Instance struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	IP     string `json:"ip"`
}

// CreateRequest is a new server. UserData is the cloud-init script.
type CreateRequest struct {
	Name     string // a host name: letters, digits and hyphens
	Region   string
	Size     string
	Image    string
	UserData string
}

// Provider is one cloud. Every call uses the account's credentials.
type Provider interface {
	// Title is the provider's name for people.
	Title() string
	// Fields are the credentials to ask for.
	Fields() []Field
	// Check makes one cheap call to see that the credentials work.
	Check(ctx context.Context, c Credentials) error
	Options(ctx context.Context, c Credentials) (Options, error)
	Create(ctx context.Context, c Credentials, req CreateRequest) (Instance, error)
	// Get reports an instance; one that no longer exists has StatusGone.
	Get(ctx context.Context, c Credentials, id string) (Instance, error)
	// Destroy deletes an instance and its disk. One already gone is no error.
	Destroy(ctx context.Context, c Credentials, id string) error
}

// Client holds the providers. Tests point their API addresses at fakes.
type Client struct {
	HTTP            *http.Client
	DigitalOceanAPI string
	HetznerAPI      string
	VultrAPI        string
	// AWSEndpoint returns EC2's address for a region.
	AWSEndpoint func(region string) string
}

func New() *Client {
	return &Client{HTTP: &http.Client{Timeout: 30 * time.Second}, DigitalOceanAPI: "https://api.digitalocean.com",
		HetznerAPI: "https://api.hetzner.cloud", VultrAPI: "https://api.vultr.com",
		AWSEndpoint: func(region string) string { return "https://ec2." + region + ".amazonaws.com" }}
}

// Names lists the providers in display order.
func (c *Client) Names() []string { return []string{"digitalocean", "hetzner", "vultr", "aws"} }

// Provider returns the provider with that name.
func (c *Client) Provider(name string) (Provider, bool) {
	switch name {
	case "digitalocean":
		return &digitalOcean{http: c.HTTP, api: c.DigitalOceanAPI}, true
	case "hetzner":
		return &hetzner{http: c.HTTP, api: c.HetznerAPI}, true
	case "vultr":
		return &vultr{http: c.HTTP, api: c.VultrAPI}, true
	case "aws":
		return &aws{http: c.HTTP, endpoint: c.AWSEndpoint, now: time.Now}, true
	}
	return nil, false
}

// APIError is an answer from a provider that was not a success.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message) }

// isNotFoundAPI reports whether a provider answered that the thing is gone.
func isNotFoundAPI(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// doJSON sends a request with an optional JSON body and decodes a JSON
// answer. message picks the error text out of a failed answer's body.
func doJSON(ctx context.Context, client *http.Client, method, url string, header http.Header, body, out any, message func([]byte) string) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := ""
		if message != nil {
			msg = message(raw)
		}
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{Status: resp.StatusCode, Message: msg}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

var notHostChar = regexp.MustCompile(`[^a-z0-9-]+`)

// HostName turns a server's name into one every provider accepts as a host
// name: lower-case letters, digits and hyphens, at most 63 characters.
func HostName(name string) string {
	h := strings.Trim(notHostChar.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(h) > 63 {
		h = strings.Trim(h[:63], "-")
	}
	if h == "" {
		h = "keel-server"
	}
	return h
}

// Images Keel can manage: what the agent supports.
var ubuntuImages = []string{"22.04", "24.04"}
