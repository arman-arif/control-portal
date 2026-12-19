package cloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
)

// vultr is the Vultr API, version 2.
type vultr struct {
	http *http.Client
	api  string
}

func (v *vultr) Title() string { return "Vultr" }

func (v *vultr) Fields() []Field {
	return []Field{{Name: "token", Label: "API key", Secret: true,
		Help: "Vultr → Account → API. Allow this panel's IP address under Access Control there, or the key is refused."}}
}

func (v *vultr) call(ctx context.Context, c Credentials, method, path string, body, out any) error {
	header := http.Header{"Authorization": {"Bearer " + c["token"]}}
	return doJSON(ctx, v.http, method, v.api+path, header, body, out, func(raw []byte) string {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(raw, &e)
		return e.Error
	})
}

func (v *vultr) Check(ctx context.Context, c Credentials) error {
	if c["token"] == "" {
		return errors.New("the API key is missing")
	}
	return v.call(ctx, c, http.MethodGet, "/v2/account", nil, nil)
}

// vultrOS are the names of the systems Keel manages, as Vultr lists them.
// Their ids are looked up, since Vultr numbers each release.
func vultrOS(version string) string { return "Ubuntu " + version + " LTS x64" }

func (v *vultr) Options(ctx context.Context, c Credentials) (Options, error) {
	var regions struct {
		Regions []struct {
			ID      string `json:"id"`
			City    string `json:"city"`
			Country string `json:"country"`
		} `json:"regions"`
	}
	if err := v.call(ctx, c, http.MethodGet, "/v2/regions?per_page=500", nil, &regions); err != nil {
		return Options{}, err
	}
	var plans struct {
		Plans []struct {
			ID          string   `json:"id"`
			VCPUs       int      `json:"vcpu_count"`
			RAM         int      `json:"ram"`
			Disk        int      `json:"disk"`
			MonthlyCost float64  `json:"monthly_cost"`
			Locations   []string `json:"locations"`
		} `json:"plans"`
	}
	if err := v.call(ctx, c, http.MethodGet, "/v2/plans?type=vc2&per_page=500", nil, &plans); err != nil {
		return Options{}, err
	}
	var systems struct {
		OS []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"os"`
	}
	if err := v.call(ctx, c, http.MethodGet, "/v2/os?per_page=500", nil, &systems); err != nil {
		return Options{}, err
	}
	out := Options{Regions: []Region{}, Sizes: []Size{}, Images: []Image{}}
	for _, r := range regions.Regions {
		out.Regions = append(out.Regions, Region{ID: r.ID, Name: r.City + ", " + r.Country})
	}
	sort.Slice(out.Regions, func(i, j int) bool { return out.Regions[i].Name < out.Regions[j].Name })
	for _, p := range plans.Plans {
		// Plans too small for a web stack, or sold nowhere, are left out.
		if p.RAM < 1024 || len(p.Locations) == 0 {
			continue
		}
		out.Sizes = append(out.Sizes, Size{ID: p.ID, VCPUs: p.VCPUs, MemoryMB: p.RAM, DiskGB: p.Disk, PriceMonthly: p.MonthlyCost, Currency: "USD", Regions: p.Locations})
	}
	sort.SliceStable(out.Sizes, func(i, j int) bool { return out.Sizes[i].PriceMonthly < out.Sizes[j].PriceMonthly })
	for _, version := range ubuntuImages {
		for _, o := range systems.OS {
			if o.Name == vultrOS(version) {
				out.Images = append(out.Images, Image{ID: strconv.Itoa(o.ID), Name: "Ubuntu " + version + " LTS"})
			}
		}
	}
	return out, nil
}

type vultrInstance struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	PowerStatus string `json:"power_status"`
	MainIP      string `json:"main_ip"`
}

func (i vultrInstance) instance() Instance {
	in := Instance{ID: i.ID, Status: StatusProvisioning}
	if i.Status == "active" {
		in.Status = StatusRunning
		if i.PowerStatus == "stopped" {
			in.Status = StatusOff
		}
	}
	if i.MainIP != "" && i.MainIP != "0.0.0.0" {
		in.IP = i.MainIP
	}
	return in
}

func (v *vultr) Create(ctx context.Context, c Credentials, req CreateRequest) (Instance, error) {
	osID, err := strconv.Atoi(req.Image)
	if err != nil || osID <= 0 {
		return Instance{}, fmt.Errorf("%q is not a Vultr system id", req.Image)
	}
	// Vultr takes the user data base64-encoded.
	body := map[string]any{"region": req.Region, "plan": req.Size, "os_id": osID, "label": req.Name, "hostname": req.Name,
		"user_data": base64.StdEncoding.EncodeToString([]byte(req.UserData)), "backups": "disabled", "tags": []string{"keel"}}
	var out struct {
		Instance vultrInstance `json:"instance"`
	}
	if err := v.call(ctx, c, http.MethodPost, "/v2/instances", body, &out); err != nil {
		return Instance{}, err
	}
	if out.Instance.ID == "" {
		return Instance{}, errors.New("Vultr answered without an instance")
	}
	return out.Instance.instance(), nil
}

var vultrID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func vultrPath(id string) (string, error) {
	if !vultrID.MatchString(id) {
		return "", fmt.Errorf("%q is not a Vultr instance id", id)
	}
	return "/v2/instances/" + id, nil
}

func (v *vultr) Get(ctx context.Context, c Credentials, id string) (Instance, error) {
	path, err := vultrPath(id)
	if err != nil {
		return Instance{}, err
	}
	var out struct {
		Instance vultrInstance `json:"instance"`
	}
	err = v.call(ctx, c, http.MethodGet, path, nil, &out)
	if isNotFoundAPI(err) {
		return Instance{ID: id, Status: StatusGone}, nil
	} else if err != nil {
		return Instance{}, err
	}
	return out.Instance.instance(), nil
}

func (v *vultr) Destroy(ctx context.Context, c Credentials, id string) error {
	path, err := vultrPath(id)
	if err != nil {
		return err
	}
	if err = v.call(ctx, c, http.MethodDelete, path, nil, nil); isNotFoundAPI(err) {
		return nil
	}
	return err
}
