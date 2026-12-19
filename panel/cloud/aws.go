package cloud

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// aws is Amazon EC2 through its Query API, signed with Signature Version 4
// on the standard library: no SDK.
type aws struct {
	http *http.Client
	// endpoint returns the EC2 address for a region; tests replace it.
	endpoint func(region string) string
	now      func() time.Time
}

const (
	ec2Version = "2016-11-15"
	// awsHomeRegion answers account-wide questions, such as which regions
	// the account can use.
	awsHomeRegion = "us-east-1"
	// awsGroupName is the security group Keel makes once per region, open
	// for SSH and the web.
	awsGroupName = "keel-web"
	awsDiskGB    = 30
	// canonicalOwner is Canonical's AWS account, the publisher of the
	// official Ubuntu images.
	canonicalOwner = "099720109477"
)

func (a *aws) Title() string { return "AWS EC2" }

func (a *aws) Fields() []Field {
	return []Field{
		{Name: "access_key", Label: "Access key ID"},
		{Name: "secret_key", Label: "Secret access key", Secret: true,
			Help: "An IAM user's access key. It needs these EC2 permissions: DescribeRegions, DescribeImages, DescribeInstances, RunInstances, TerminateInstances, CreateTags, DescribeSecurityGroups, CreateSecurityGroup and AuthorizeSecurityGroupIngress. Servers go into each region's default VPC."},
	}
}

var (
	awsRegion     = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
	awsInstanceID = regexp.MustCompile(`^i-[0-9a-f]{8,17}$`)
	awsAccessKey  = regexp.MustCompile(`^[A-Z0-9]{16,128}$`)
)

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// signV4 signs req for a service in a region, as AWS Signature Version 4
// describes: it sets X-Amz-Date and Authorization. Every header already on
// the request is signed, with Host.
func signV4(req *http.Request, body []byte, accessKey, secretKey, region, service string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	date := amzDate[:8]
	req.Header.Set("X-Amz-Date", amzDate)

	names := []string{"host"}
	headers := map[string]string{"host": req.URL.Host}
	for k, v := range req.Header {
		name := strings.ToLower(k)
		names = append(names, name)
		headers[name] = strings.Join(strings.Fields(strings.Join(v, ",")), " ")
	}
	sort.Strings(names)
	var canonicalHeaders strings.Builder
	for _, n := range names {
		canonicalHeaders.WriteString(n + ":" + headers[n] + "\n")
	}
	signed := strings.Join(names, ";")
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	// Query strings must be sorted by key; url.Values.Encode does that.
	canonical := strings.Join([]string{req.Method, path, req.URL.Query().Encode(), canonicalHeaders.String(), signed, sha256Hex(body)}, "\n")
	scope := date + "/" + region + "/" + service + "/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	key := hmacSHA256(hmacSHA256(hmacSHA256(hmacSHA256([]byte("AWS4"+secretKey), date), region), service), "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(key, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+signature)
}

// awsError is what EC2 answers when it refuses.
type awsErrorBody struct {
	Errors []struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	} `xml:"Errors>Error"`
}

// call runs one EC2 action in a region and decodes its XML answer.
func (a *aws) call(ctx context.Context, c Credentials, region, action string, params url.Values, out any) error {
	if !awsRegion.MatchString(region) {
		return fmt.Errorf("%q is not an AWS region", region)
	}
	if params == nil {
		params = url.Values{}
	}
	params.Set("Action", action)
	params.Set("Version", ec2Version)
	body := []byte(params.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint(region)+"/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	signV4(req, body, c["access_key"], c["secret_key"], region, "ec2", a.now())
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e awsErrorBody
		msg := strings.TrimSpace(string(raw))
		if xml.Unmarshal(raw, &e) == nil && len(e.Errors) > 0 {
			msg = e.Errors[0].Code + ": " + e.Errors[0].Message
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{Status: resp.StatusCode, Message: msg}
	}
	if out == nil {
		return nil
	}
	return xml.Unmarshal(raw, out)
}

// awsCode reports whether err is EC2 refusing with an error code that
// starts with prefix.
func awsCode(err error, prefix string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && strings.HasPrefix(apiErr.Message, prefix)
}

func (a *aws) checkCredentials(c Credentials) error {
	if !awsAccessKey.MatchString(c["access_key"]) {
		return errors.New("the access key ID is letters and digits, like AKIA…")
	}
	if c["secret_key"] == "" {
		return errors.New("the secret access key is missing")
	}
	return nil
}

type awsRegions struct {
	Regions []struct {
		Name string `xml:"regionName"`
	} `xml:"regionInfo>item"`
}

func (a *aws) regions(ctx context.Context, c Credentials) ([]string, error) {
	if err := a.checkCredentials(c); err != nil {
		return nil, err
	}
	var out awsRegions
	if err := a.call(ctx, c, awsHomeRegion, "DescribeRegions", nil, &out); err != nil {
		return nil, err
	}
	names := []string{}
	for _, r := range out.Regions {
		if awsRegion.MatchString(r.Name) {
			names = append(names, r.Name)
		}
	}
	sort.Strings(names)
	return names, nil
}

func (a *aws) Check(ctx context.Context, c Credentials) error {
	_, err := a.regions(ctx, c)
	return err
}

// awsSizes are general-purpose types that suit a web server. EC2 has
// hundreds; these cover small to medium, on x86.
var awsSizes = []Size{
	{ID: "t3.micro", VCPUs: 2, MemoryMB: 1024}, {ID: "t3.small", VCPUs: 2, MemoryMB: 2048}, {ID: "t3.medium", VCPUs: 2, MemoryMB: 4096},
	{ID: "t3.large", VCPUs: 2, MemoryMB: 8192}, {ID: "t3.xlarge", VCPUs: 4, MemoryMB: 16384},
	{ID: "m6i.large", VCPUs: 2, MemoryMB: 8192}, {ID: "m6i.xlarge", VCPUs: 4, MemoryMB: 16384},
	{ID: "c6i.large", VCPUs: 2, MemoryMB: 4096}, {ID: "c6i.xlarge", VCPUs: 4, MemoryMB: 8192},
}

// awsImageNames are the name patterns of Canonical's Ubuntu server images.
var awsImageNames = map[string]string{
	"ubuntu-22.04": "ubuntu/images/hvm-ssd*/ubuntu-jammy-22.04-amd64-server-*",
	"ubuntu-24.04": "ubuntu/images/hvm-ssd*/ubuntu-noble-24.04-amd64-server-*",
}

func (a *aws) Options(ctx context.Context, c Credentials) (Options, error) {
	regions, err := a.regions(ctx, c)
	if err != nil {
		return Options{}, err
	}
	out := Options{Regions: []Region{}, Sizes: []Size{}, Images: []Image{}}
	for _, r := range regions {
		out.Regions = append(out.Regions, Region{ID: r, Name: r})
	}
	for _, s := range awsSizes {
		s.DiskGB, s.Regions = awsDiskGB, []string{}
		out.Sizes = append(out.Sizes, s)
	}
	for _, v := range ubuntuImages {
		out.Images = append(out.Images, Image{ID: "ubuntu-" + v, Name: "Ubuntu " + v + " LTS"})
	}
	return out, nil
}

// latestImage finds Canonical's newest image for one of Keel's systems in a
// region.
func (a *aws) latestImage(ctx context.Context, c Credentials, region, image string) (id, rootDevice string, err error) {
	pattern, ok := awsImageNames[image]
	if !ok {
		return "", "", fmt.Errorf("Keel does not manage servers made from the image %q", image)
	}
	params := url.Values{"Owner.1": {canonicalOwner},
		"Filter.1.Name": {"name"}, "Filter.1.Value.1": {pattern},
		"Filter.2.Name": {"state"}, "Filter.2.Value.1": {"available"},
		"Filter.3.Name": {"architecture"}, "Filter.3.Value.1": {"x86_64"}}
	var out struct {
		Images []struct {
			ID         string `xml:"imageId"`
			Created    string `xml:"creationDate"`
			RootDevice string `xml:"rootDeviceName"`
		} `xml:"imagesSet>item"`
	}
	if err := a.call(ctx, c, region, "DescribeImages", params, &out); err != nil {
		return "", "", err
	}
	if len(out.Images) == 0 {
		return "", "", fmt.Errorf("no Ubuntu image for %s was found in %s", image, region)
	}
	// Creation dates are ISO 8601, so the latest sorts last.
	sort.Slice(out.Images, func(i, j int) bool { return out.Images[i].Created < out.Images[j].Created })
	newest := out.Images[len(out.Images)-1]
	if newest.RootDevice == "" {
		newest.RootDevice = "/dev/sda1"
	}
	return newest.ID, newest.RootDevice, nil
}

// securityGroup returns the id of Keel's security group in the region's
// default VPC, making it on first use: SSH, HTTP and HTTPS from anywhere.
func (a *aws) securityGroup(ctx context.Context, c Credentials, region string) (string, error) {
	var found struct {
		Groups []struct {
			ID string `xml:"groupId"`
		} `xml:"securityGroupInfo>item"`
	}
	find := url.Values{"Filter.1.Name": {"group-name"}, "Filter.1.Value.1": {awsGroupName}}
	if err := a.call(ctx, c, region, "DescribeSecurityGroups", find, &found); err != nil {
		return "", err
	}
	if len(found.Groups) > 0 {
		return found.Groups[0].ID, nil
	}
	var made struct {
		ID string `xml:"groupId"`
	}
	create := url.Values{"GroupName": {awsGroupName}, "GroupDescription": {"Keel servers: SSH and web from anywhere"}}
	if err := a.call(ctx, c, region, "CreateSecurityGroup", create, &made); err != nil {
		return "", err
	}
	rules := url.Values{"GroupId": {made.ID}}
	for i, port := range []string{"22", "80", "443"} {
		p := "IpPermissions." + strconv.Itoa(i+1) + "."
		rules.Set(p+"IpProtocol", "tcp")
		rules.Set(p+"FromPort", port)
		rules.Set(p+"ToPort", port)
		rules.Set(p+"IpRanges.1.CidrIp", "0.0.0.0/0")
	}
	if err := a.call(ctx, c, region, "AuthorizeSecurityGroupIngress", rules, nil); err != nil {
		return "", err
	}
	return made.ID, nil
}

type awsInstances struct {
	Instances []awsInstance `xml:"reservationSet>item>instancesSet>item"`
}

type awsInstance struct {
	ID    string `xml:"instanceId"`
	State string `xml:"instanceState>name"`
	IP    string `xml:"ipAddress"`
}

// An instance id alone doesn't say where it is, so Keel's id for an EC2
// server is region:instance.
func (i awsInstance) instance(region string) Instance {
	in := Instance{ID: region + ":" + i.ID, Status: StatusProvisioning, IP: i.IP}
	switch i.State {
	case "running":
		in.Status = StatusRunning
	case "stopping", "stopped":
		in.Status = StatusOff
	case "shutting-down", "terminated":
		in.Status = StatusGone
	}
	return in
}

func (a *aws) Create(ctx context.Context, c Credentials, req CreateRequest) (Instance, error) {
	size := -1
	for i, s := range awsSizes {
		if s.ID == req.Size {
			size = i
		}
	}
	if size < 0 {
		return Instance{}, fmt.Errorf("%q is not a size Keel offers on EC2", req.Size)
	}
	image, rootDevice, err := a.latestImage(ctx, c, req.Region, req.Image)
	if err != nil {
		return Instance{}, err
	}
	group, err := a.securityGroup(ctx, c, req.Region)
	if err != nil {
		return Instance{}, err
	}
	params := url.Values{
		"ImageId": {image}, "InstanceType": {req.Size}, "MinCount": {"1"}, "MaxCount": {"1"},
		"UserData":                                     {base64.StdEncoding.EncodeToString([]byte(req.UserData))},
		"SecurityGroupId.1":                            {group},
		"BlockDeviceMapping.1.DeviceName":              {rootDevice},
		"BlockDeviceMapping.1.Ebs.VolumeSize":          {strconv.Itoa(awsDiskGB)},
		"BlockDeviceMapping.1.Ebs.VolumeType":          {"gp3"},
		"BlockDeviceMapping.1.Ebs.DeleteOnTermination": {"true"},
		"TagSpecification.1.ResourceType":              {"instance"},
		"TagSpecification.1.Tag.1.Key":                 {"Name"},
		"TagSpecification.1.Tag.1.Value":               {req.Name},
		"TagSpecification.1.Tag.2.Key":                 {"managed-by"},
		"TagSpecification.1.Tag.2.Value":               {"keel"},
	}
	var out struct {
		Instances []awsInstance `xml:"instancesSet>item"`
	}
	if err := a.call(ctx, c, req.Region, "RunInstances", params, &out); err != nil {
		return Instance{}, err
	}
	if len(out.Instances) == 0 || !awsInstanceID.MatchString(out.Instances[0].ID) {
		return Instance{}, errors.New("EC2 answered without an instance")
	}
	return out.Instances[0].instance(req.Region), nil
}

func splitAWSID(id string) (region, instance string, err error) {
	region, instance, ok := strings.Cut(id, ":")
	if !ok || !awsRegion.MatchString(region) || !awsInstanceID.MatchString(instance) {
		return "", "", fmt.Errorf("%q is not an EC2 instance Keel made", id)
	}
	return region, instance, nil
}

func (a *aws) Get(ctx context.Context, c Credentials, id string) (Instance, error) {
	region, instance, err := splitAWSID(id)
	if err != nil {
		return Instance{}, err
	}
	var out awsInstances
	err = a.call(ctx, c, region, "DescribeInstances", url.Values{"InstanceId.1": {instance}}, &out)
	if awsCode(err, "InvalidInstanceID.NotFound") || err == nil && len(out.Instances) == 0 {
		return Instance{ID: id, Status: StatusGone}, nil
	} else if err != nil {
		return Instance{}, err
	}
	return out.Instances[0].instance(region), nil
}

func (a *aws) Destroy(ctx context.Context, c Credentials, id string) error {
	region, instance, err := splitAWSID(id)
	if err != nil {
		return err
	}
	if err = a.call(ctx, c, region, "TerminateInstances", url.Values{"InstanceId.1": {instance}}, nil); awsCode(err, "InvalidInstanceID.NotFound") {
		return nil
	}
	return err
}
