package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
)

// digitalOcean is the DigitalOcean API, version 2.
type digitalOcean struct {
	http *http.Client
	api  string
}

func (d *digitalOcean) Title() string { return "DigitalOcean" }

func (d *digitalOcean) Fields() []Field {
	return []Field{{Name: "token", Label: "API token", Secret: true,
		Help: "A personal access token with read and write access: DigitalOcean → API → Tokens → Generate New Token."}}
}

func (d *digitalOcean) call(ctx context.Context, c Credentials, method, path string, body, out any) error {
	h := http.Header{"Authorization": {"Bearer " + c["token"]}}
	return doJSON(ctx, d.http, method, d.api+path, h, body, out, func(raw []byte) string {
		var e struct {
			Message string `json:"message"`
		}
		json.Unmarshal(raw, &e)
		return e.Message
	})
}

func (d *digitalOcean) Check(ctx context.Context, c Credentials) error {
	if c["token"] == "" {
		return errors.New("the API token is missing")
	}
	return d.call(ctx, c, http.MethodGet, "/v2/account", nil, nil)
}

func (d *digitalOcean) Options(ctx context.Context, c Credentials) (Options, error) {
	var regions struct {
		Regions []struct {
			Slug      string `json:"slug"`
			Name      string `json:"name"`
			Available bool   `json:"available"`
		} `json:"regions"`
	}
	if err := d.call(ctx, c, http.MethodGet, "/v2/regions?per_page=200", nil, &regions); err != nil {
		return Options{}, err
	}
	var sizes struct {
		Sizes []struct {
			Slug         string   `json:"slug"`
			Memory       int      `json:"memory"`
			VCPUs        int      `json:"vcpus"`
			Disk         int      `json:"disk"`
			PriceMonthly float64  `json:"price_monthly"`
			Available    bool     `json:"available"`
			Regions      []string `json:"regions"`
		} `json:"sizes"`
	}
	if err := d.call(ctx, c, http.MethodGet, "/v2/sizes?per_page=200", nil, &sizes); err != nil {
		return Options{}, err
	}
	out := Options{Regions: []Region{}, Sizes: []Size{}, Images: []Image{}}
	for _, r := range regions.Regions {
		if r.Available {
			out.Regions = append(out.Regions, Region{ID: r.Slug, Name: r.Name})
		}
	}
	sort.Slice(out.Regions, func(i, j int) bool { return out.Regions[i].Name < out.Regions[j].Name })
	for _, s := range sizes.Sizes {
		if s.Available {
			out.Sizes = append(out.Sizes, Size{ID: s.Slug, VCPUs: s.VCPUs, MemoryMB: s.Memory, DiskGB: s.Disk,
				PriceMonthly: s.PriceMonthly, Currency: "USD", Regions: s.Regions})
		}
	}
	sort.SliceStable(out.Sizes, func(i, j int) bool { return out.Sizes[i].PriceMonthly < out.Sizes[j].PriceMonthly })
	for _, v := range ubuntuImages {
		out.Images = append(out.Images, Image{ID: "ubuntu-" + v[:2] + "-" + v[3:] + "-x64", Name: "Ubuntu " + v + " LTS"})
	}
	return out, nil
}

type doDroplet struct {
	ID       int64  `json:"id"`
	Status   string `json:"status"`
	Networks struct {
		V4 []struct {
			IP   string `json:"ip_address"`
			Type string `json:"type"`
		} `json:"v4"`
	} `json:"networks"`
}

func (dr doDroplet) instance() Instance {
	in := Instance{ID: strconv.FormatInt(dr.ID, 10), Status: StatusProvisioning}
	switch dr.Status {
	case "active":
		in.Status = StatusRunning
	case "off", "archive":
		in.Status = StatusOff
	}
	for _, n := range dr.Networks.V4 {
		if n.Type == "public" {
			in.IP = n.IP
		}
	}
	return in
}

func (d *digitalOcean) Create(ctx context.Context, c Credentials, req CreateRequest) (Instance, error) {
	if !slices.ContainsFunc(ubuntuImages, func(v string) bool { return req.Image == "ubuntu-"+v[:2]+"-"+v[3:]+"-x64" }) {
		return Instance{}, fmt.Errorf("Keel does not manage servers made from the image %q", req.Image)
	}
	body := map[string]any{"name": req.Name, "region": req.Region, "size": req.Size, "image": req.Image,
		"user_data": req.UserData, "monitoring": true, "tags": []string{"keel"}}
	var out struct {
		Droplet doDroplet `json:"droplet"`
	}
	if err := d.call(ctx, c, http.MethodPost, "/v2/droplets", body, &out); err != nil {
		return Instance{}, err
	}
	if out.Droplet.ID == 0 {
		return Instance{}, errors.New("DigitalOcean answered without a droplet")
	}
	return out.Droplet.instance(), nil
}

// dropletPath refuses anything but a droplet number, so an id can't reach
// another part of the API.
func dropletPath(id string) (string, error) {
	if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 {
		return "", fmt.Errorf("%q is not a droplet id", id)
	}
	return "/v2/droplets/" + id, nil
}

func (d *digitalOcean) Get(ctx context.Context, c Credentials, id string) (Instance, error) {
	path, err := dropletPath(id)
	if err != nil {
		return Instance{}, err
	}
	var out struct {
		Droplet doDroplet `json:"droplet"`
	}
	err = d.call(ctx, c, http.MethodGet, path, nil, &out)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return Instance{ID: id, Status: StatusGone}, nil
	} else if err != nil {
		return Instance{}, err
	}
	return out.Droplet.instance(), nil
}

func (d *digitalOcean) Destroy(ctx context.Context, c Credentials, id string) error {
	path, err := dropletPath(id)
	if err != nil {
		return err
	}
	err = d.call(ctx, c, http.MethodDelete, path, nil, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}
