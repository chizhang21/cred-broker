package integration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

const oidcBroker = "https://127.0.0.1:8443"

func waitOIDCStatus(t *testing.T, endpoint string, want int) {
	t.Helper()
	c := http.Client{Timeout: time.Second}
	for range 80 {
		resp, err := c.Get(endpoint)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == want {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("endpoint %s did not return %d", endpoint, want)
}

func startOIDCBroker(t *testing.T, dsn, issuer string) func() {
	t.Helper()
	waitOIDCStatus(t, issuer+"/.well-known/openid-configuration", http.StatusOK)
	cmd := exec.Command(os.Getenv("BROKER_BIN"))
	cmd.Env = append(os.Environ(),
		"DATABASE_URL="+dsn,
		"BAO_KV_URL="+baoURL+"secret", "BAO_TOKEN="+limitedToken(t),
		"OIDC_ISSUER="+issuer, "OIDC_CLIENT_ID=broker", "OIDC_CLIENT_SECRET=oidc-test-client",
		"OIDC_REDIRECT_URL="+oidcBroker+"/callback",
		"TLS_CERT=/lab/server.crt", "TLS_KEY=/lab/server.key", "GATEWAY_CA=/lab/ca.crt")
	var logs bytes.Buffer
	cmd.Stderr = &logs
	cmd.Stdout = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		cmd.Process.Signal(os.Interrupt)
		if err := cmd.Wait(); err != nil {
			t.Error("broker did not exit cleanly")
		}
		for _, s := range []string{"oidc-test-client", "oidc-test-password", "code=", "id_token", "access_token"} {
			if strings.Contains(logs.String(), s) {
				t.Error("sensitive OIDC data in broker logs")
			}
		}
	})
	t.Cleanup(stop)
	waitOIDCStatus(t, oidcBroker+"/v1/me", http.StatusUnauthorized)
	return stop
}

// Run the browser leg against Dex's local password connector. All three
// negative cases submit valid test credentials and exercise the code flow.
func dexLogin(t *testing.T, issuer, change string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Timeout: 5 * time.Second, Jar: jar}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	r, err := c.Get(oidcBroker + "/login")
	if err != nil {
		t.Fatal("could not start login")
	}
	r.Body.Close()
	auth, err := r.Location()
	if err != nil || r.StatusCode != 302 || !strings.HasPrefix(auth.String(), issuer+"/auth?") {
		t.Fatal("missing Dex authorization redirect")
	}
	q := auth.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("nonce") == "" || q.Get("state") == "" {
		t.Fatal("missing PKCE, nonce or state")
	}
	if change != "" && change != "disabled" {
		q.Set(change, oauth2.GenerateVerifier())
		auth.RawQuery = q.Encode()
	}
	c.CheckRedirect = nil
	r, err = c.Get(auth.String())
	if err != nil {
		t.Fatal("Dex login page unavailable")
	}
	r.Body.Close()
	page := r.Request.URL
	if r.StatusCode != 200 || !strings.HasPrefix(page.String(), issuer+"/auth/local/") {
		t.Fatalf("expected Dex password form, status=%d path=%s", r.StatusCode, page.Path)
	}
	r, err = c.PostForm(page.String(), url.Values{"login": {"alice@example.invalid"}, "password": {"oidc-test-password"}})
	if err != nil {
		t.Fatal("Dex form submission failed")
	}
	r.Body.Close()
	want := 200
	path := "/v1/me"
	if change != "" {
		want = 401
		path = "/callback"
	}
	if change == "disabled" {
		want = 403
	}
	if r.Request.URL.Path != path || r.Request.URL.Host != "127.0.0.1:8443" || r.StatusCode != want {
		t.Fatalf("unexpected authorization result, change=%q status=%d path=%s", change, r.StatusCode, r.Request.URL.Path)
	}
	return c
}

type oidcProfile struct {
	UserID string
	Keys   []struct{ KeyID string }
}

func oidcMe(t *testing.T, c *http.Client, want int) oidcProfile {
	t.Helper()
	r, err := c.Get(oidcBroker + "/v1/me")
	if err != nil {
		t.Fatal("could not request user profile")
	}
	defer r.Body.Close()
	if r.StatusCode != want {
		t.Fatalf("profile status=%d want=%d", r.StatusCode, want)
	}
	var me oidcProfile
	if want == 200 {
		if err := json.NewDecoder(r.Body).Decode(&me); err != nil || me.UserID == "" || me.Keys == nil {
			t.Fatal("missing user profile")
		}
	}
	return me
}

func TestOIDC(t *testing.T) {
	if os.Getenv("OIDC_LAB") != "1" {
		t.Skip("run bash hack/oidc.sh")
	}
	s := labStore(t)
	const first = "https://127.0.0.2:5556/dex"
	const second = "https://127.0.0.2:5557/dex"
	dsn := runtimeDatabase(t, s)
	stop := startOIDCBroker(t, dsn, first)
	for _, change := range []string{"state", "nonce", "code_challenge"} {
		oidcMe(t, dexLogin(t, first, change), 401)
	}
	c := dexLogin(t, first, "")
	alice := oidcMe(t, c, 200).UserID
	if _, err := s.DB.Exec(t.Context(), "INSERT INTO registrars SELECT 'lab', issuer, subject FROM users WHERE id=$1", alice); err != nil {
		t.Fatal(err)
	}
	register := func(c *http.Client, owner string, want int) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"ownerId": owner})
		req, err := http.NewRequest("PUT", oidcBroker+"/v1/gateways/lab/keys/first-key", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Cred-Broker", "1")
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("registrar status %d, want %d", resp.StatusCode, want)
		}
	}
	register(c, alice, 204)
	req, err := http.NewRequest("POST", oidcBroker+"/logout", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Cred-Broker", "1")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal("logout request failed")
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatal("logout failed")
	}
	oidcMe(t, c, 401)
	var remaining int
	if err := s.DB.QueryRow(t.Context(), "SELECT count(*) FROM sessions").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("unexpected session after failed callbacks and logout")
	}
	c = dexLogin(t, first, "")
	if p := oidcMe(t, c, 200); p.UserID != alice || len(p.Keys) != 1 || p.Keys[0].KeyID != "first-key" {
		t.Fatal("repeated login changed identity or key ownership")
	}
	stop()
	startOIDCBroker(t, dsn, second)
	var profiles [2]oidcProfile
	t.Run("concurrent first login", func(t *testing.T) {
		for i := range profiles {
			t.Run("browser", func(t *testing.T) {
				t.Parallel()
				profiles[i] = oidcMe(t, dexLogin(t, second, ""), 200)
			})
		}
	})
	other := profiles[0]
	if other.UserID == "" || other.UserID != profiles[1].UserID {
		t.Fatal("concurrent logins must share one account")
	}
	var matched bool
	err = s.DB.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM users a JOIN users b USING(subject)
	 WHERE a.id=$1 AND b.id=$2 AND a.issuer=$3 AND b.issuer=$4)`, alice, other.UserID, first, second).Scan(&matched)
	if err != nil || !matched || other.UserID == alice || len(other.Keys) != 0 {
		t.Fatal("same subject with different issuers must have separate identities and keys")
	}
	oidcMe(t, c, 401)
	secondBrowser := dexLogin(t, second, "")
	register(secondBrowser, alice, 403)
	if _, err := s.DB.Exec(t.Context(), "UPDATE users SET active=false WHERE id=$1", other.UserID); err != nil {
		t.Fatal(err)
	}
	oidcMe(t, secondBrowser, 401)
	oidcMe(t, dexLogin(t, second, "disabled"), 401)
	t.Log("Dex HTTPS login, PKCE, state, nonce, logout, issuer and session isolation passed")
}
