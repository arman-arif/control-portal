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

// hetzner is the Hetzner Cloud API, version 1.
type hetzner struct {
	http *http.Client
	api  string
}

func (h *hetzner) Title() string { return "Hetzner Cloud" }

func (h *hetzner) Fields() []Field {
	return []Field{{Name: "token", Label: "API token", Secret: true,
		Help: "A token with Read & Write permission: Hetzner Cloud Console → your project → Security → API tokens. A token belongs to one project."}}
}

func (h *hetzner) call(ctx context.Context, c Credentials, method, path string, body, out any) error {
	header := http.Header{"Authorization": {"Bearer " + c["token"]}}
	return doJSON(ctx, h.http, method, h.api+path, header, body, out, func(raw []byte) string {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		json.Unmarshal(raw, &e)
		return e.Error.Message
	})
}

func (h *hetzner) Check(ctx context.Context, c Credentials) error {
	if c["token"] == "" {
		return errors.New("the API token is missing")
	}
	return h.call(ctx, c, http.MethodGet, "/v1/locations", nil, nil)
}

func hetznerImage(version string) string { return "ubuntu-" + version }

func (h *hetzner) Options(ctx context.Context, c Credentials) (Options, error) {
	var locations struct {
		Locations []struct {
			Name    string `json:"name"`
			City    string `json:"city"`
			Country string `json:"country"`
		} `json:"locations"`
	}
	if err := h.call(ctx, c, http.MethodGet, "/v1/locations", nil, &locations); err != nil {
		return Options{}, err
	}
	var types struct {
		ServerTypes []struct {
			Name        string  `json:"name"`
			Cores       int     `json:"cores"`
			Memory      float64 `json:"memory"` // GB
			Disk        int     `json:"disk"`
			Deprecated  bool    `json:"deprecated"`
			Deprecation *struct {
				Announced string `json:"announced"`
			} `json:"deprecation"`
			Prices []struct {
				Location     string `json:"location"`
				PriceMonthly struct {
					Net string `json:"net"`
				} `json:"price_monthly"`
			} `json:"prices"`
		} `json:"server_types"`
	}
	if err := h.call(ctx, c, http.MethodGet, "/v1/server_types?per_page=50", nil, &types); err != nil {
		return Options{}, err
	}
	out := Options{Regions: []Region{}, Sizes: []Size{}, Images: []Image{}}
	for _, l := range locations.Locations {
		out.Regions = append(out.Regions, Region{ID: l.Name, Name: l.City + ", " + l.Country + " (" + l.Name + ")"})
	}
	sort.Slice(out.Regions, func(i, j int) bool { return out.Regions[i].Name < out.Regions[j].Name })
	for _, t := range types.ServerTypes {
		if t.Deprecated || t.Deprecation != nil || len(t.Prices) == 0 {
			continue
		}
		s := Size{ID: t.Name, VCPUs: t.Cores, MemoryMB: int(t.Memory * 1024), DiskGB: t.Disk, Currency: "EUR", Regions: []string{}}
		for _, p := range t.Prices {
			s.Regions = append(s.Regions, p.Location)
			// A type costs about the same everywhere; show the lowest.
			if price, err := strconv.ParseFloat(p.PriceMonthly.Net, 64); err == nil && (s.PriceMonthly == 0 || price < s.PriceMonthly) {
				s.PriceMonthly = float64(int(price*100+0.5)) / 100
			}
		}
		out.Sizes = append(out.Sizes, s)
	}
	sort.SliceStable(out.Sizes, func(i, j int) bool { return out.Sizes[i].PriceMonthly < out.Sizes[j].PriceMonthly })
	for _, v := range ubuntuImages {
		out.Images = append(out.Images, Image{ID: hetznerImage(v), Name: "Ubuntu " + v + " LTS"})
	}
	return out, nil
}

type hetznerServer struct {
	ID        int64  `json:"id"`
	Status    string `json:"status"`
	PublicNet struct {
		IPv4 *struct {
			IP string `json:"ip"`
		} `json:"ipv4"`
	} `json:"public_net"`
}

func (s hetznerServer) instance() Instance {
	in := Instance{ID: strconv.FormatInt(s.ID, 10), Status: StatusProvisioning}
	switch s.Status {
	case "running":
		in.Status = StatusRunning
	case "off", "stopping":
		in.Status = StatusOff
	case "deleting":
		in.Status = StatusGone
	}
	if s.PublicNet.IPv4 != nil {
		in.IP = s.PublicNet.IPv4.IP
	}
	return in
}

func (h *hetzner) Create(ctx context.Context, c Credentials, req CreateRequest) (Instance, error) {
	if !slices.ContainsFunc(ubuntuImages, func(v string) bool { return req.Image == hetznerImage(v) }) {
		return Instance{}, fmt.Errorf("Keel does not manage servers made from the image %q", req.Image)
	}
	body := map[string]any{"name": req.Name, "server_type": req.Size, "image": req.Image, "location": req.Region,
		"user_data": req.UserData, "start_after_create": true, "labels": map[string]string{"managed-by": "keel"}}
	var out struct {
		Server hetznerServer `json:"server"`
	}
	if err := h.call(ctx, c, http.MethodPost, "/v1/servers", body, &out); err != nil {
		return Instance{}, err
	}
	if out.Server.ID == 0 {
		return Instance{}, errors.New("Hetzner answered without a server")
	}
	return out.Server.instance(), nil
}

func hetznerPath(id string) (string, error) {
	if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 {
		return "", fmt.Errorf("%q is not a Hetzner server id", id)
	}
	return "/v1/servers/" + id, nil
}

func (h *hetzner) Get(ctx context.Context, c Credentials, id string) (Instance, error) {
	path, err := hetznerPath(id)
	if err != nil {
		return Instance{}, err
	}
	var out struct {
		Server hetznerServer `json:"server"`
	}
	err = h.call(ctx, c, http.MethodGet, path, nil, &out)
	if isNotFoundAPI(err) {
		return Instance{ID: id, Status: StatusGone}, nil
	} else if err != nil {
		return Instance{}, err
	}
	return out.Server.instance(), nil
}

func (h *hetzner) Destroy(ctx context.Context, c Credentials, id string) error {
	path, err := hetznerPath(id)
	if err != nil {
		return err
	}
	if err = h.call(ctx, c, http.MethodDelete, path, nil, nil); isNotFoundAPI(err) {
		return nil
	}
	return err
}
