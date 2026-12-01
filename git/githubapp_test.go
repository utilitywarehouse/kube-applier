package git

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func testKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("could not generate key: %v", err)
	}
	return key
}

func keyPEM(t *testing.T, key *rsa.PrivateKey, pkcs8 bool) []byte {
	t.Helper()
	var der []byte
	var err error
	blockType := "RSA PRIVATE KEY"
	if pkcs8 {
		blockType = "PRIVATE KEY"
		der, err = x509.MarshalPKCS8PrivateKey(key)
	} else {
		der = x509.MarshalPKCS1PrivateKey(key)
	}
	if err != nil {
		t.Fatalf("could not marshal key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
}

func writeKey(t *testing.T, key *rsa.PrivateKey) string {
	t.Helper()
	path := t.TempDir() + "/app.pem"
	if err := os.WriteFile(path, keyPEM(t, key, true), 0600); err != nil {
		t.Fatalf("could not write key: %v", err)
	}
	return path
}

func TestGitHubAppTokenEnv(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "")

	token, err := NewGitHubAppToken("5924029", "185834305", "/keys/app.pem")
	if err != nil {
		t.Fatalf("NewGitHubAppToken: %v", err)
	}
	token.tokenFile = "/dir with space/token"

	got := token.Env()
	want := []string{
		"GIT_CONFIG_COUNT=5",
		"GIT_CONFIG_KEY_0=url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_0=github.com:",
		"GIT_CONFIG_KEY_1=url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_1=git@github.com:",
		"GIT_CONFIG_KEY_2=url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_2=ssh://github.com/",
		"GIT_CONFIG_KEY_3=url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_3=ssh://git@github.com/",
		"GIT_CONFIG_KEY_4=credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_4=" + `!f() {
  case "$1" in
    get)
      echo username=x-access-token
      echo "password=$(cat '/dir with space/token')"
      ;;
    erase)
      t='/dir with space/token'
      while IFS= read -r l; do
        case "$l" in
          password=*) p="${l#password=}" ;;
        esac
      done
      if [ "$p" = "$(cat "$t" 2>/dev/null)" ]; then
        : > "$t.rejected"
      fi
      ;;
  esac
}; f`,
		"GIT_TERMINAL_PROMPT=0",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestGitHubAppTokenRefresh(t *testing.T) {
	key := testKey(t)
	expires := time.Now().Add(time.Hour).Truncate(time.Second)
	var gotAuth string
	var gotBody map[string]map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/185834305/access_tokens" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("could not decode body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"ghs_test","expires_at":"` + expires.Format(time.RFC3339) + `"}`))
	}))
	defer server.Close()
	setAPIBaseURL(t, server.URL)

	token, err := NewGitHubAppToken("5924029", "185834305", writeKey(t, key))
	if err != nil {
		t.Fatalf("NewGitHubAppToken: %v", err)
	}
	if err := token.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	signed := strings.TrimPrefix(gotAuth, "Bearer ")
	parsed, err := jwt.ParseSigned(signed, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		t.Fatalf("could not parse JWT: %v", err)
	}
	var claims jwt.Claims
	if err := parsed.Claims(&key.PublicKey, &claims); err != nil {
		t.Fatalf("could not verify JWT: %v", err)
	}
	if claims.Issuer != "5924029" {
		t.Errorf("issuer = %q", claims.Issuer)
	}
	if got := gotBody["permissions"]["contents"]; got != "read" {
		t.Errorf("permissions.contents = %q, want read", got)
	}

	data, err := os.ReadFile(token.tokenFile)
	if err != nil {
		t.Fatalf("could not read token file: %v", err)
	}
	if string(data) != "ghs_test" {
		t.Errorf("token file = %q", data)
	}
	info, err := os.Stat(token.tokenFile)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("token file mode = %v, want 0600", info.Mode().Perm())
	}
	if token.refresh < 15*time.Minute || token.refresh > 25*time.Minute {
		t.Errorf("refresh = %v, want between 15m and 25m", token.refresh)
	}
}

func TestGitHubAppTokenRefreshKeepsPreviousToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()
	setAPIBaseURL(t, server.URL)

	token, err := NewGitHubAppToken("1", "2", writeKey(t, testKey(t)))
	if err != nil {
		t.Fatalf("NewGitHubAppToken: %v", err)
	}
	if err := os.WriteFile(token.tokenFile, []byte("ghs_old"), 0600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := token.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh: want an error")
	}
	data, err := os.ReadFile(token.tokenFile)
	if err != nil {
		t.Fatalf("could not read token file: %v", err)
	}
	if string(data) != "ghs_old" {
		t.Errorf("token file = %q, want the previous token", data)
	}
}

func TestGitHubAppTokenValidation(t *testing.T) {
	if _, err := NewGitHubAppToken("", "2", "/key"); err == nil {
		t.Error("want an error when the app id is missing")
	}
	if _, err := NewGitHubAppToken("1", "", "/key"); err == nil {
		t.Error("want an error when the installation id is missing")
	}
	if _, err := NewGitHubAppToken("1", "2", ""); err == nil {
		t.Error("want an error when the key path is missing")
	}

	token, err := NewGitHubAppToken("", "", "")
	if err != nil {
		t.Errorf("want no error when nothing is set: %v", err)
	}
	if token != nil {
		t.Error("want a nil token when nothing is set")
	}
}

func TestParsePrivateKey(t *testing.T) {
	key := testKey(t)
	for _, pkcs8 := range []bool{false, true} {
		got, err := parsePrivateKey(keyPEM(t, key, pkcs8))
		if err != nil {
			t.Fatalf("parsePrivateKey(pkcs8=%v): %v", pkcs8, err)
		}
		if !got.Equal(key) {
			t.Errorf("parsePrivateKey(pkcs8=%v) returned a different key", pkcs8)
		}
	}
	if _, err := parsePrivateKey([]byte("not a key")); err == nil {
		t.Error("want an error for a non-PEM key")
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/tmp/token":        "'/tmp/token'",
		"/dir with space/x": "'/dir with space/x'",
		"/it's":             `'/it'\''s'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func setAPIBaseURL(t *testing.T, url string) {
	t.Helper()
	old := gitHubAPIBaseURL
	gitHubAPIBaseURL = url
	t.Cleanup(func() { gitHubAPIBaseURL = old })
}

func TestGitHubAppTokenErase(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for _, tc := range []struct {
		name       string
		seed       string
		reject     string
		wantMarker bool
	}{
		{"rejected token is marked", "ghs_ABC123", "ghs_ABC123", true},
		{"newer token is left alone", "ghs_ABC123", "ghs_OLD", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, err := NewGitHubAppToken("1", "2", writeKey(t, testKey(t)))
			if err != nil {
				t.Fatalf("NewGitHubAppToken: %v", err)
			}
			token.tokenFile = filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token.tokenFile, []byte(tc.seed), 0600); err != nil {
				t.Fatalf("seed: %v", err)
			}

			cmd := exec.Command("git", "credential", "reject")
			cmd.Env = append(os.Environ(), token.Env()...)
			cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\nusername=x-access-token\npassword=" + tc.reject + "\n\n")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git credential reject: %v: %s", err, out)
			}

			if _, err := os.Stat(token.tokenFile); err != nil {
				t.Errorf("token file was removed: %v", err)
			}
			_, err = os.Stat(token.rejectedFile())
			if marked := err == nil; marked != tc.wantMarker {
				t.Errorf("token marked as rejected = %v, want %v", marked, tc.wantMarker)
			}
		})
	}
}

func TestGitHubAppTokenRunRemintsDiscardedToken(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"ghs_new","expires_at":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`))
	}))
	defer server.Close()
	setAPIBaseURL(t, server.URL)

	token, err := NewGitHubAppToken("1", "2", writeKey(t, testKey(t)))
	if err != nil {
		t.Fatalf("NewGitHubAppToken: %v", err)
	}
	if err := token.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	token.checkInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go token.Run(ctx)

	if err := os.Remove(token.tokenFile); err != nil {
		t.Fatalf("could not discard the token: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(token.tokenFile); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(token.tokenFile); err != nil {
		t.Fatal("a discarded token was not minted again")
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("minted %d times, want 2", got)
	}
}

func TestJitter(t *testing.T) {
	t.Parallel()

	for range 100 {
		got := jitter(20 * time.Minute)
		if got < 15*time.Minute || got > 25*time.Minute {
			t.Fatalf("jitter(20m) = %v, want between 15m and 25m", got)
		}
	}
}

func TestGitHubAppTokenEnvKeepsExistingConfig(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "2")

	token, err := NewGitHubAppToken("1", "2", "/keys/app.pem")
	if err != nil {
		t.Fatalf("NewGitHubAppToken: %v", err)
	}
	got := token.Env()
	if got[0] != "GIT_CONFIG_COUNT=7" {
		t.Errorf("GIT_CONFIG_COUNT = %q, want 7", got[0])
	}
	if got[1] != "GIT_CONFIG_KEY_2=url.https://github.com/.insteadOf" {
		t.Errorf("first key = %q, want it to start at 2", got[1])
	}
}

func TestGitHubAppTokenRefreshClearsRejection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"ghs_new","expires_at":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`))
	}))
	defer server.Close()
	setAPIBaseURL(t, server.URL)

	token, err := NewGitHubAppToken("1", "2", writeKey(t, testKey(t)))
	if err != nil {
		t.Fatalf("NewGitHubAppToken: %v", err)
	}
	if err := os.WriteFile(token.rejectedFile(), nil, 0600); err != nil {
		t.Fatalf("could not mark the token as rejected: %v", err)
	}
	if err := token.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if _, err := os.Stat(token.rejectedFile()); err == nil {
		t.Error("the rejection marker survived a mint")
	}
}

func TestGitHubAppTokenStopRemovesToken(t *testing.T) {
	token, err := NewGitHubAppToken("1", "2", writeKey(t, testKey(t)))
	if err != nil {
		t.Fatalf("NewGitHubAppToken: %v", err)
	}
	if err := os.WriteFile(token.tokenFile, []byte("ghs"), 0600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	token.Stop()

	if _, err := os.Stat(token.dir); !os.IsNotExist(err) {
		t.Errorf("token directory still exists: %v", err)
	}
}

func TestGitHubAppTokenStartMintsBeforeReturning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"ghs_start","expires_at":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`))
	}))
	defer server.Close()
	setAPIBaseURL(t, server.URL)

	token, err := NewGitHubAppToken("1", "2", writeKey(t, testKey(t)))
	if err != nil {
		t.Fatalf("NewGitHubAppToken: %v", err)
	}
	token.Start(context.Background())
	defer token.Stop()

	data, err := os.ReadFile(token.tokenFile)
	if err != nil {
		t.Fatalf("no token was written before Start returned: %v", err)
	}
	if string(data) != "ghs_start" {
		t.Errorf("token = %q, want ghs_start", data)
	}
}
