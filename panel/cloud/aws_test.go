package cloud

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// awsExampleSecret is the secret key of AWS's published signing examples,
// put together here so scanners don't take it for a real one.
var awsExampleSecret = "wJalrXUtnFEMI" + "/K7MDENG+" + "bPxRfiCYEXAMPLEKEY"

// TestSignV4Vector signs AWS's "get-vanilla" test request and compares with
// the signature AWS publishes for it.
func TestSignV4Vector(t *testing.T) {
	req, _ := http.NewRequest("GET", "https://example.amazonaws.com/", nil)
	signV4(req, nil, "AKIDEXAMPLE", awsExampleSecret, "us-east-1", "service", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, " +
		"Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization\n got %s\nwant %s", got, want)
	}
	if req.Header.Get("X-Amz-Date") != "20150830T123600Z" {
		t.Fatalf("X-Amz-Date = %q", req.Header.Get("X-Amz-Date"))
	}
}

// fakeEC2 answers the actions Keel uses. It checks every request's
// signature by signing the same request itself.
type fakeEC2 struct {
	t         *testing.T
	accessKey string
	secretKey string
	now       time.Time
	calls     []url.Values
	hosts     []string
	groups    map[string]string // by region
	instances map[string]string // id -> state
}

func (f *fakeEC2) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	fail := func(status int, code, msg string) {
		w.WriteHeader(status)
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Response><Errors><Error><Code>`+code+`</Code><Message>`+msg+`</Message></Error></Errors><RequestID>x</RequestID></Response>`)
	}
	// The region is in the credential scope: .../20261220/eu-central-1/ec2/aws4_request
	auth := r.Header.Get("Authorization")
	scope := strings.Split(strings.TrimPrefix(strings.Split(auth, ",")[0], "AWS4-HMAC-SHA256 Credential="), "/")
	if len(scope) != 5 || scope[0] != f.accessKey {
		fail(401, "AuthFailure", "AWS was not able to validate the provided access credentials")
		return
	}
	region := scope[2]
	check, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.Path, nil)
	check.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	signV4(check, body, f.accessKey, f.secretKey, region, "ec2", f.now)
	if check.Header.Get("Authorization") != auth || r.Header.Get("X-Amz-Date") != check.Header.Get("X-Amz-Date") {
		fail(401, "AuthFailure", "AWS was not able to validate the provided access credentials")
		return
	}
	p, _ := url.ParseQuery(string(body))
	f.calls = append(f.calls, p)
	f.hosts = append(f.hosts, region)
	if p.Get("Version") != ec2Version {
		fail(400, "InvalidParameterValue", "bad version")
		return
	}
	ok := func(xml string) { io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>`+xml) }
	switch p.Get("Action") {
	case "DescribeRegions":
		ok(`<DescribeRegionsResponse><regionInfo><item><regionName>eu-central-1</regionName><regionEndpoint>ec2.eu-central-1.amazonaws.com</regionEndpoint></item>
			<item><regionName>ap-southeast-1</regionName></item></regionInfo></DescribeRegionsResponse>`)
	case "DescribeImages":
		if p.Get("Owner.1") != canonicalOwner || !strings.Contains(p.Get("Filter.1.Value.1"), "ubuntu-noble-24.04-amd64-server-") {
			fail(400, "InvalidParameterValue", "unexpected image query")
			return
		}
		ok(`<DescribeImagesResponse><imagesSet>
			<item><imageId>ami-0aaa1111bbbb2222c</imageId><creationDate>2026-10-01T03:00:00.000Z</creationDate><rootDeviceName>/dev/sda1</rootDeviceName></item>
			<item><imageId>ami-0ccc3333dddd4444e</imageId><creationDate>2026-12-01T03:00:00.000Z</creationDate><rootDeviceName>/dev/sda1</rootDeviceName></item>
			<item><imageId>ami-0eee5555ffff6666a</imageId><creationDate>2026-11-01T03:00:00.000Z</creationDate><rootDeviceName>/dev/sda1</rootDeviceName></item>
			</imagesSet></DescribeImagesResponse>`)
	case "DescribeSecurityGroups":
		if id := f.groups[region]; id != "" {
			ok(`<DescribeSecurityGroupsResponse><securityGroupInfo><item><groupId>` + id + `</groupId><groupName>keel-web</groupName></item></securityGroupInfo></DescribeSecurityGroupsResponse>`)
		} else {
			ok(`<DescribeSecurityGroupsResponse><securityGroupInfo/></DescribeSecurityGroupsResponse>`)
		}
	case "CreateSecurityGroup":
		f.groups[region] = "sg-0123456789abcdef0"
		ok(`<CreateSecurityGroupResponse><return>true</return><groupId>sg-0123456789abcdef0</groupId></CreateSecurityGroupResponse>`)
	case "AuthorizeSecurityGroupIngress":
		ok(`<AuthorizeSecurityGroupIngressResponse><return>true</return></AuthorizeSecurityGroupIngressResponse>`)
	case "RunInstances":
		f.instances["i-0abc1234def567890"] = "pending"
		ok(`<RunInstancesResponse><reservationId>r-1</reservationId><instancesSet><item><instanceId>i-0abc1234def567890</instanceId>
			<instanceState><code>0</code><name>pending</name></instanceState></item></instancesSet></RunInstancesResponse>`)
	case "DescribeInstances":
		state, found := f.instances[p.Get("InstanceId.1")]
		if !found {
			fail(400, "InvalidInstanceID.NotFound", "The instance ID '"+p.Get("InstanceId.1")+"' does not exist")
			return
		}
		ip := ""
		if state == "running" {
			ip = "<ipAddress>203.0.113.77</ipAddress>"
		}
		ok(`<DescribeInstancesResponse><reservationSet><item><instancesSet><item><instanceId>` + p.Get("InstanceId.1") + `</instanceId>
			<instanceState><code>16</code><name>` + state + `</name></instanceState>` + ip + `</item></instancesSet></item></reservationSet></DescribeInstancesResponse>`)
	case "TerminateInstances":
		if _, found := f.instances[p.Get("InstanceId.1")]; !found {
			fail(400, "InvalidInstanceID.NotFound", "The instance ID does not exist")
			return
		}
		f.instances[p.Get("InstanceId.1")] = "terminated"
		ok(`<TerminateInstancesResponse><instancesSet><item><instanceId>` + p.Get("InstanceId.1") + `</instanceId></item></instancesSet></TerminateInstancesResponse>`)
	default:
		fail(400, "InvalidAction", "The action "+p.Get("Action")+" is not valid for this web service.")
	}
}

func TestAWS(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)
	fake := &fakeEC2{t: t, accessKey: "AKIA" + "KEELTESTACCESS00", secretKey: strings.Repeat("Sk9+", 10), now: now, groups: map[string]string{}, instances: map[string]string{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	p := &aws{http: http.DefaultClient, endpoint: func(string) string { return srv.URL }, now: func() time.Time { return now }}
	creds := Credentials{"access_key": fake.accessKey, "secret_key": fake.secretKey}
	ctx := context.Background()

	if err := p.Check(ctx, creds); err != nil {
		t.Fatal(err)
	}
	// A wrong secret makes a signature EC2 refuses; its message comes through.
	err := p.Check(ctx, Credentials{"access_key": fake.accessKey, "secret_key": "wrong"})
	if err == nil || !strings.Contains(err.Error(), "AuthFailure: AWS was not able to validate") {
		t.Fatalf("wrong secret: %v", err)
	}
	if err := p.Check(ctx, Credentials{"access_key": "not a key", "secret_key": "x"}); err == nil || len(fake.calls) != 1 {
		t.Fatalf("malformed access key: %v, calls %d", err, len(fake.calls))
	}

	opts, err := p.Options(ctx, creds)
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Regions) != 2 || opts.Regions[0].ID != "ap-southeast-1" || len(opts.Sizes) != len(awsSizes) || opts.Sizes[0].ID != "t3.micro" || opts.Sizes[0].DiskGB != awsDiskGB ||
		len(opts.Sizes[0].Regions) != 0 || len(opts.Images) != 2 || opts.Images[1].ID != "ubuntu-24.04" {
		t.Fatalf("options %+v", opts)
	}
	if fake.hosts[len(fake.hosts)-1] != awsHomeRegion {
		t.Fatalf("regions were asked of %s", fake.hosts[len(fake.hosts)-1])
	}

	before := len(fake.calls)
	inst, err := p.Create(ctx, creds, CreateRequest{Name: "web-1", Region: "eu-central-1", Size: "t3.small", Image: "ubuntu-24.04", UserData: userData})
	if err != nil || inst != (Instance{ID: "eu-central-1:i-0abc1234def567890", Status: StatusProvisioning}) {
		t.Fatalf("create %+v, %v", inst, err)
	}
	actions := []string{}
	for i := before; i < len(fake.calls); i++ {
		actions = append(actions, fake.calls[i].Get("Action"))
		if fake.hosts[i] != "eu-central-1" {
			t.Errorf("%s was signed for %s", fake.calls[i].Get("Action"), fake.hosts[i])
		}
	}
	if strings.Join(actions, ",") != "DescribeImages,DescribeSecurityGroups,CreateSecurityGroup,AuthorizeSecurityGroupIngress,RunInstances" {
		t.Fatalf("actions %v", actions)
	}
	rules, run := fake.calls[len(fake.calls)-2], fake.calls[len(fake.calls)-1]
	for i, port := range []string{"22", "80", "443"} {
		prefix := "IpPermissions." + string(rune('1'+i)) + "."
		if rules.Get(prefix+"FromPort") != port || rules.Get(prefix+"ToPort") != port || rules.Get(prefix+"IpProtocol") != "tcp" || rules.Get(prefix+"IpRanges.1.CidrIp") != "0.0.0.0/0" {
			t.Errorf("rule %d: %v", i+1, rules)
		}
	}
	sent, _ := base64.StdEncoding.DecodeString(run.Get("UserData"))
	// The newest of Canonical's images, not the first listed.
	if run.Get("ImageId") != "ami-0ccc3333dddd4444e" || run.Get("InstanceType") != "t3.small" || run.Get("MinCount") != "1" || run.Get("MaxCount") != "1" ||
		run.Get("SecurityGroupId.1") != "sg-0123456789abcdef0" || string(sent) != userData || run.Get("TagSpecification.1.Tag.1.Value") != "web-1" ||
		run.Get("BlockDeviceMapping.1.DeviceName") != "/dev/sda1" || run.Get("BlockDeviceMapping.1.Ebs.VolumeSize") != "30" {
		t.Fatalf("RunInstances %v", run)
	}
	// The second server in a region reuses the group.
	before = len(fake.calls)
	if _, err := p.Create(ctx, creds, CreateRequest{Name: "web-2", Region: "eu-central-1", Size: "t3.micro", Image: "ubuntu-24.04", UserData: userData}); err != nil {
		t.Fatal(err)
	}
	if len(fake.calls)-before != 3 {
		t.Fatalf("second create made %d calls", len(fake.calls)-before)
	}
	for name, bad := range map[string]CreateRequest{
		"a size Keel doesn't offer": {Name: "x", Region: "eu-central-1", Size: "p5.48xlarge", Image: "ubuntu-24.04"},
		"another image":             {Name: "x", Region: "eu-central-1", Size: "t3.micro", Image: "ami-123"},
		"not a region":              {Name: "x", Region: "evil.example.com/", Size: "t3.micro", Image: "ubuntu-24.04"},
	} {
		before = len(fake.calls)
		if _, err := p.Create(ctx, creds, bad); err == nil || len(fake.calls) != before {
			t.Errorf("%s: %v, %d calls", name, err, len(fake.calls)-before)
		}
	}

	if got, err := p.Get(ctx, creds, inst.ID); err != nil || got.Status != StatusProvisioning || got.IP != "" {
		t.Fatalf("get %+v, %v", got, err)
	}
	fake.instances["i-0abc1234def567890"] = "running"
	if got, _ := p.Get(ctx, creds, inst.ID); got.Status != StatusRunning || got.IP != "203.0.113.77" || got.ID != inst.ID {
		t.Fatalf("get %+v", got)
	}
	if got, err := p.Get(ctx, creds, "eu-central-1:i-0000000000000dead"); err != nil || got.Status != StatusGone {
		t.Fatalf("get of a missing instance %+v, %v", got, err)
	}
	if err := p.Destroy(ctx, creds, inst.ID); err != nil || fake.instances["i-0abc1234def567890"] != "terminated" {
		t.Fatalf("destroy: %v, %v", err, fake.instances)
	}
	if got, _ := p.Get(ctx, creds, inst.ID); got.Status != StatusGone {
		t.Fatalf("a terminated instance reads %+v", got)
	}
	if err := p.Destroy(ctx, creds, "eu-central-1:i-0000000000000dead"); err != nil {
		t.Fatalf("destroying an instance that is gone: %v", err)
	}
	for _, id := range []string{"", "i-0abc1234def567890", "eu-central-1:", "evil.example.com:i-0abc1234def567890", "eu-central-1:i-0abc/../x", "eu-central-1:4711"} {
		before = len(fake.calls)
		if err := p.Destroy(ctx, creds, id); err == nil || len(fake.calls) != before {
			t.Errorf("destroy %q: %v", id, err)
		}
	}
}
