package git

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/utilitywarehouse/kube-applier/log"
)

// gitHubAPIBaseURL is a variable so tests can point at a stub server.
var gitHubAPIBaseURL = "https://api.github.com"

// GitHubAppToken mints installation tokens for a GitHub App and keeps one on
// disk for git to use as an https credential.
type GitHubAppToken struct {
	appID          string
	installationID string
	privateKeyFile string
	tokenFile      string
	dir            string
	cancel         context.CancelFunc
	client         *http.Client
	// refresh is how long a token is used before it is replaced. A third of
	// the lifetime leaves room for the five-minute retries before the token
	// expires.
	refresh time.Duration
	// checkInterval is how often Run checks whether the token needs replacing.
	checkInterval time.Duration
	mintedAt      time.Time
	nextAttempt   time.Time
	done          chan struct{}
}

// NewGitHubAppToken prepares a token source. It returns (nil, nil) when none
// of the three values is set, so the caller can treat a nil token as disabled.
// The token is written to a file only this process can read, next to nothing
// else, so a stale token from a previous run is never picked up.
func NewGitHubAppToken(appID, installationID, privateKeyFile string) (*GitHubAppToken, error) {
	if appID == "" && installationID == "" && privateKeyFile == "" {
		return nil, nil
	}
	if appID == "" || installationID == "" || privateKeyFile == "" {
		return nil, errors.New("git-github-app-id, git-github-app-installation-id and git-github-app-private-key-file must be set together")
	}
	dir, err := os.MkdirTemp("", "kube-applier-github-app-")
	if err != nil {
		return nil, fmt.Errorf("could not create token directory: %w", err)
	}
	return &GitHubAppToken{
		dir:            dir,
		appID:          appID,
		installationID: installationID,
		privateKeyFile: privateKeyFile,
		tokenFile:      filepath.Join(dir, "token"),
		client:         &http.Client{Timeout: 10 * time.Second},
		refresh:        time.Hour / 3,
		checkInterval:  time.Minute,
	}, nil
}

// Refresh mints a token and replaces the file git reads. On failure the
// previous token stays in place, so git keeps working until it expires.
func (g *GitHubAppToken) Refresh(ctx context.Context) error {
	keyPEM, err := os.ReadFile(g.privateKeyFile)
	if err != nil {
		return fmt.Errorf("could not read private key: %w", err)
	}
	key, err := parsePrivateKey(keyPEM)
	if err != nil {
		return err
	}
	signed, err := signedJWT(g.appID, key, time.Now())
	if err != nil {
		return fmt.Errorf("could not sign app JWT: %w", err)
	}
	token, expiresAt, err := g.gitAppToken(ctx, signed)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(g.tokenFile, []byte(token)); err != nil {
		return fmt.Errorf("could not write token: %w", err)
	}
	// A rejected token is replaced; there is nothing left to report.
	_ = os.Remove(g.rejectedFile())
	// GitHub installation tokens last an hour. Refreshing at a third of the
	// lifetime leaves room for retries if the API is unavailable; the jitter
	// keeps instances that started together from minting at the same moment.
	g.refresh = jitter(time.Until(expiresAt) / 3)
	if g.refresh < time.Minute {
		g.refresh = time.Minute
	}
	g.mintedAt = time.Now()
	log.Logger("githubapp").Info("minted a github app token", "expires", expiresAt.UTC().Format(time.RFC3339))
	return nil
}

// Start mints the first token and keeps it fresh until ctx is cancelled. A
// failed mint is logged and retried, so a GitHub outage does not stop a
// deployment whose bases need no credentials.
func (g *GitHubAppToken) Start(ctx context.Context) {
	ctx, g.cancel = context.WithCancel(ctx)
	// Mint before returning: main clones the root repository next, and a
	// missing token would fail that clone instead of being retried.
	g.refreshIfNeeded(ctx, time.Now())
	g.done = make(chan struct{})
	go func() {
		defer close(g.done)
		g.Run(ctx)
	}()
}

// Stop cancels the refresh loop and removes the token from disk.
func (g *GitHubAppToken) Stop() {
	if g.cancel != nil {
		g.cancel()
		<-g.done
	}
	_ = os.RemoveAll(g.dir)
}

// Run keeps a token on disk until ctx is cancelled, minting one when the
// current token is too old, missing, or has been rejected.
func (g *GitHubAppToken) Run(ctx context.Context) {
	g.refreshIfNeeded(ctx, time.Now())

	ticker := time.NewTicker(g.checkInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			g.refreshIfNeeded(ctx, now)
		}
	}
}

// jitter spreads d by up to a quarter either way. A fleet that restarts
// together would otherwise call GitHub in lockstep.
func jitter(d time.Duration) time.Duration {
	return time.Duration(float64(d) * (0.75 + rand.Float64()/2))
}

func (g *GitHubAppToken) refreshIfNeeded(ctx context.Context, now time.Time) {
	if !g.needsRefresh() {
		return
	}
	// A missing or rejected token must not wait out a mint backoff.
	rejected := g.rejected()
	if now.Before(g.nextAttempt) && !g.missing() && !rejected {
		return
	}
	if rejected {
		log.Logger("githubapp").Warn("github rejected the app token, minting another")
	}
	if err := g.Refresh(ctx); err != nil {
		log.Logger("githubapp").Error("could not refresh github app token, keeping the previous one", "error", err)
		g.nextAttempt = now.Add(jitter(refreshRetry))
	}
}

func (g *GitHubAppToken) needsRefresh() bool {
	return g.missing() || g.rejected() || time.Since(g.mintedAt) >= g.refresh
}

func (g *GitHubAppToken) missing() bool {
	_, err := os.Stat(g.tokenFile)
	return err != nil
}

// rejected reports whether git told the helper that GitHub refused the token.
func (g *GitHubAppToken) rejected() bool {
	_, err := os.Stat(g.rejectedFile())
	return err == nil
}

func (g *GitHubAppToken) rejectedFile() string {
	return g.tokenFile + ".rejected"
}

// gitHubConfig rewrites the ssh forms of GitHub remotes to https, the only
// scheme the installation token can authenticate.
var gitHubConfig = [][2]string{
	{"url.https://github.com/.insteadOf", "github.com:"},
	{"url.https://github.com/.insteadOf", "git@github.com:"},
	{"url.https://github.com/.insteadOf", "ssh://github.com/"},
	{"url.https://github.com/.insteadOf", "ssh://git@github.com/"},
}

// refreshRetry is how long to wait after a failed mint before trying again.
const refreshRetry = 5 * time.Minute

// gitCredentialHelper answers git's credential protocol. On erase git tells us
// the token was rejected; the marker keeps a concurrent refresh from being
// undone by a request that used the previous token.
const gitCredentialHelper = `!f() {
  case "$1" in
    get)
      echo username=x-access-token
      echo "password=$(cat @TOKEN@)"
      ;;
    erase)
      t=@TOKEN@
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
}; f`

// Env returns the git configuration that points ssh and scp style GitHub
// remotes at https and supplies the token as a credential. The helper reads
// the file when git asks, so a refreshed token needs no new process.
func (g *GitHubAppToken) Env() []string {
	helper := strings.ReplaceAll(gitCredentialHelper, "@TOKEN@", shellQuote(g.tokenFile))
	entries := append(gitHubConfig[:len(gitHubConfig):len(gitHubConfig)], [2]string{"credential.https://github.com.helper", helper})

	// Continue the environment's configuration instead of replacing it.
	start := 0
	if n, err := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT")); err == nil && n > 0 {
		start = n
	}
	env := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", start+len(entries))}
	for i, entry := range entries {
		env = append(env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", start+i, entry[0]),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", start+i, entry[1]),
		)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0")
}

// gitAppToken exchanges the App JWT for an installation access token,
// scoped to contents:read so the token can fetch private repos but not write.
func (g *GitHubAppToken) gitAppToken(ctx context.Context, signed string) (string, time.Time, error) {
	endpoint := fmt.Sprintf("%s/app/installations/%s/access_tokens", gitHubAPIBaseURL, url.PathEscape(g.installationID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(`{"permissions":{"contents":"read"}}`))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+signed)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := g.client.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("could not request installation token: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", time.Time{}, fmt.Errorf("github returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", time.Time{}, fmt.Errorf("could not decode installation token: %w", err)
	}
	if out.Token == "" {
		return "", time.Time{}, errors.New("github returned an empty installation token")
	}
	if out.ExpiresAt.IsZero() {
		log.Logger("githubapp").Warn("github did not return an expiry, assuming an hour")
		out.ExpiresAt = time.Now().Add(time.Hour)
	}
	return out.Token, out.ExpiresAt, nil
}

func signedJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		return "", err
	}
	claims := jwt.Claims{
		Issuer:   appID,
		IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute)),
		Expiry:   jwt.NewNumericDate(now.Add(9 * time.Minute)),
	}
	return jwt.Signed(signer).Claims(claims).Serialize()
}

// parsePrivateKey accepts both PEM encodings GitHub hands out.
func parsePrivateKey(keyPEM []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("private key is not PEM encoded")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("could not parse private key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not RSA")
	}
	return key, nil
}

func writeFileAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".token-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
