package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

// softKey is a passkey in software: an ES256 key that answers WebAuthn
// ceremonies the way a browser and authenticator would, with "none"
// attestation.
type softKey struct {
	t      *testing.T
	id     []byte
	key    *ecdsa.PrivateKey
	origin string
	rpID   string
	count  uint32
}

func newSoftKey(t *testing.T, origin, rpID string) *softKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	rand.Read(id)
	return &softKey{t: t, id: id, key: k, origin: origin, rpID: rpID}
}

var b64u = base64.RawURLEncoding

func (k *softKey) clientData(typ, challenge string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": k.origin, "crossOrigin": false})
	return b
}

func (k *softKey) authData(flags byte, extra []byte) []byte {
	rp := sha256.Sum256([]byte(k.rpID))
	d := append(rp[:], flags)
	d = binary.BigEndian.AppendUint32(d, k.count)
	return append(d, extra...)
}

// create answers navigator.credentials.create options.
func (k *softKey) create(options map[string]any) map[string]any {
	pk := options["publicKey"].(map[string]any)
	pad := func(b []byte) []byte { return append(make([]byte, 32-len(b)), b...) }
	cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: pad(k.key.X.Bytes()), -3: pad(k.key.Y.Bytes())})
	if err != nil {
		k.t.Fatal(err)
	}
	attested := make([]byte, 16) // AAGUID
	attested = binary.BigEndian.AppendUint16(attested, uint16(len(k.id)))
	attested = append(append(attested, k.id...), cose...)
	// User present, user verified, attested credential data.
	auth := k.authData(0x01|0x04|0x40, attested)
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": auth})
	if err != nil {
		k.t.Fatal(err)
	}
	return map[string]any{
		"id": b64u.EncodeToString(k.id), "rawId": b64u.EncodeToString(k.id), "type": "public-key",
		"response": map[string]any{
			"attestationObject": b64u.EncodeToString(att),
			"clientDataJSON":    b64u.EncodeToString(k.clientData("webauthn.create", pk["challenge"].(string))),
		},
	}
}

// get answers navigator.credentials.get options, counting one use.
func (k *softKey) get(options map[string]any, userHandle []byte) map[string]any {
	pk := options["publicKey"].(map[string]any)
	k.count++
	auth := k.authData(0x01|0x04, nil)
	client := k.clientData("webauthn.get", pk["challenge"].(string))
	ch := sha256.Sum256(client)
	digest := sha256.Sum256(append(append([]byte{}, auth...), ch[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, k.key, digest[:])
	if err != nil {
		k.t.Fatal(err)
	}
	return map[string]any{
		"id": b64u.EncodeToString(k.id), "rawId": b64u.EncodeToString(k.id), "type": "public-key",
		"response": map[string]any{
			"authenticatorData": b64u.EncodeToString(auth),
			"clientDataJSON":    b64u.EncodeToString(client),
			"signature":         b64u.EncodeToString(sig),
			"userHandle":        b64u.EncodeToString(userHandle),
		},
	}
}

func TestPasskeysUnavailable(t *testing.T) {
	for publicURL, want := range map[string]string{
		"http://panel.test":        "HTTPS",
		"https://203.0.113.5:8080": "domain name",
		"https://panel.test":       "",
		"http://localhost:8080":    "",
	} {
		a := &API{cfg: Config{PublicURL: publicURL}}
		_, err := a.webAuthn()
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", publicURL, err)
		}
	}
	srv, _ := newTestAPI(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var st struct {
		Unavailable string `json:"passkeys_unavailable"`
	}
	c.do("GET", "/api/account/2fa", nil, &st)
	if !strings.Contains(st.Unavailable, "HTTPS") {
		t.Fatalf("status %+v", st)
	}
	if code := c.do("POST", "/api/account/2fa/passkeys", map[string]string{"password": "password123"}, nil); code != 409 {
		t.Fatalf("begin on plain HTTP = %d", code)
	}
}

func TestPasskeys(t *testing.T) {
	const origin = "http://keel.localhost"
	srv, a := newTestAPI(t, func(cfg *Config) { cfg.PublicURL = origin })
	a.logins = newRateLimiter(100, loginWindow)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	withPassword := func(p string) map[string]string { return map[string]string{"password": p} }

	type passkey struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	var st struct {
		Enabled     bool      `json:"enabled"`
		Passkeys    []passkey `json:"passkeys"`
		Left        int       `json:"recovery_left"`
		Unavailable string    `json:"passkeys_unavailable"`
	}
	c.do("GET", "/api/account/2fa", nil, &st)
	if st.Unavailable != "" || st.Enabled {
		t.Fatalf("start %+v", st)
	}

	add := func(k *softKey, name string) (int, []string) {
		t.Helper()
		var options map[string]any
		if code := c.do("POST", "/api/account/2fa/passkeys", withPassword("password123"), &options); code != 200 {
			t.Fatalf("begin = %d", code)
		}
		var res struct {
			Codes []string `json:"recovery_codes"`
		}
		code := c.do("POST", "/api/account/2fa/passkeys/finish", map[string]any{"name": name, "credential": k.create(options)}, &res)
		return code, res.Codes
	}
	laptop := newSoftKey(t, origin, "keel.localhost")
	if code, codes := add(laptop, " Laptop "); code != 200 || len(codes) != 10 {
		t.Fatalf("first passkey = %d %v", code, codes)
	}
	phone := newSoftKey(t, origin, "keel.localhost")
	if code, codes := add(phone, ""); code != 200 || codes != nil {
		t.Fatalf("second passkey = %d %v", code, codes)
	}
	if code, _ := add(laptop, "Again"); code != 409 {
		t.Fatalf("same passkey twice = %d", code)
	}
	evil := newSoftKey(t, "https://evil.example.com", "keel.localhost")
	if code, _ := add(evil, "Evil"); code != 422 {
		t.Fatalf("passkey made for another origin = %d", code)
	}
	if code := c.do("POST", "/api/account/2fa/passkeys/finish", map[string]any{"credential": phone.create(map[string]any{"publicKey": map[string]any{"challenge": "x"}})}, nil); code != 409 {
		t.Fatalf("finish without begin = %d", code)
	}
	c.do("GET", "/api/account/2fa", nil, &st)
	if !st.Enabled || len(st.Passkeys) != 2 || st.Passkeys[0].Name != "Laptop" || st.Passkeys[1].Name != "Passkey" || st.Left != 10 {
		t.Fatalf("after adding %+v", st)
	}
	if code := c.do("PATCH", "/api/account/2fa/passkeys/"+strconv.FormatInt(st.Passkeys[1].ID, 10), map[string]string{"name": "Phone"}, nil); code != 204 {
		t.Fatalf("rename = %d", code)
	}

	// Logging in with a passkey.
	var handle []byte
	passkeyLogin := func(k *softKey) (*client, int) {
		t.Helper()
		b := login2(t, srv.URL, "passkey,recovery")
		var options map[string]any
		if code := b.do("POST", "/api/auth/2fa/passkey", nil, &options); code != 200 {
			t.Fatalf("begin login = %d", code)
		}
		if handle == nil {
			// The user handle is the random WebAuthn id, given at
			// registration; read it back from the store for the answer.
			var err error
			if handle, err = a.store.WebAuthnID(t.Context(), 1, nil); err != nil || len(handle) != 64 {
				t.Fatalf("handle %x %v", handle, err)
			}
		}
		return b, b.do("POST", "/api/auth/2fa", map[string]any{"method": "passkey", "credential": k.get(options, handle)}, nil)
	}
	b, code := passkeyLogin(laptop)
	if code != 200 {
		t.Fatalf("passkey login = %d", code)
	}
	if code := b.do("GET", "/api/auth/me", nil, nil); code != 200 {
		t.Fatalf("/me = %d", code)
	}
	if _, code := passkeyLogin(phone); code != 200 {
		t.Fatalf("second passkey login = %d", code)
	}

	// A copied key (its count goes back) is refused.
	laptop.count = 0
	if _, code := passkeyLogin(laptop); code != 401 {
		t.Fatalf("count went back = %d", code)
	}
	laptop.count = 10

	// A challenge is answered once; an old answer doesn't work for a new login.
	b = login2(t, srv.URL, "passkey,recovery")
	var options map[string]any
	b.do("POST", "/api/auth/2fa/passkey", nil, &options)
	answer := laptop.get(options, handle)
	wrong := evil.get(options, handle)
	if code := b.do("POST", "/api/auth/2fa", map[string]any{"method": "passkey", "credential": wrong}, nil); code != 401 {
		t.Fatalf("unknown key = %d", code)
	}
	if code := b.do("POST", "/api/auth/2fa", map[string]any{"method": "passkey", "credential": answer}, nil); code != 401 {
		t.Fatalf("answer after the challenge was used = %d", code)
	}
	b2 := login2(t, srv.URL, "passkey,recovery")
	b2.do("POST", "/api/auth/2fa/passkey", nil, nil)
	if code := b2.do("POST", "/api/auth/2fa", map[string]any{"method": "passkey", "credential": answer}, nil); code != 401 {
		t.Fatalf("answer for another login = %d", code)
	}

	// Removing needs the password; removing the last drops the recovery codes.
	if code := c.do("DELETE", "/api/account/2fa/passkeys/"+strconv.FormatInt(st.Passkeys[0].ID, 10), withPassword(strings.Repeat("x", 12)), nil); code != 403 {
		t.Fatalf("delete with a wrong password = %d", code)
	}
	for _, p := range st.Passkeys {
		if code := c.do("DELETE", "/api/account/2fa/passkeys/"+strconv.FormatInt(p.ID, 10), withPassword("password123"), nil); code != 204 {
			t.Fatalf("delete = %d", code)
		}
	}
	c.do("GET", "/api/account/2fa", nil, &st)
	if st.Enabled || len(st.Passkeys) != 0 || st.Left != 0 {
		t.Fatalf("after deleting %+v", st)
	}
	if code := c.do("DELETE", "/api/account/2fa/passkeys/"+"999", withPassword("password123"), nil); code != 404 {
		t.Fatalf("delete unknown = %d", code)
	}
}
