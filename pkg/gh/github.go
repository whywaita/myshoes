package gh

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"sync"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	"github.com/google/go-github/v80/github"
	"github.com/m4ns0ur/httpcache"
	"github.com/patrickmn/go-cache"
	"github.com/whywaita/myshoes/pkg/config"
	"golang.org/x/oauth2"
)

// githubHTTPClientTimeout is the maximum duration of a single GitHub API
// request (including connection, TLS handshake and response). Without it a
// stalled connection to the GitHub API blocks forever, which can hang callers
// such as the /metrics collector and the starter loop.
const githubHTTPClientTimeout = 10 * time.Second

// newGitHubHTTPClient creates an *http.Client for the GitHub API with a bounded
// timeout so no single request can hang indefinitely.
func newGitHubHTTPClient(rt http.RoundTripper) *http.Client {
	return &http.Client{
		Transport: rt,
		Timeout:   githubHTTPClientTimeout,
	}
}

var (
	// ErrNotFound is error for not found
	ErrNotFound = fmt.Errorf("not found")

	// ResponseCache is cache variable
	responseCache = cache.New(5*time.Minute, 10*time.Minute)

	// rateLimitRemain is remaining of Rate limit, for metrics
	rateLimitRemain = sync.Map{}
	// rateLimitLimit is limit of Rate limit, for metrics
	rateLimitLimit = sync.Map{}

	// httpCache is shareable response cache
	httpCache = httpcache.NewMemoryCache()
	// appTransport is transport for GitHub Apps
	appTransport = ghinstallation.AppsTransport{}
	// installationTransports is map of ghinstallation.Transport for cache token of installation.
	// key: installationID, value: ghinstallation.Transport
	installationTransports = sync.Map{}
)

// InitializeCache create a cache
func InitializeCache(appID int64, appPEM []byte) error {
	tr := httpcache.NewTransport(httpCache)
	itr, err := ghinstallation.NewAppsTransport(tr, appID, appPEM)
	if err != nil {
		return fmt.Errorf("failed to create Apps transport: %w", err)
	}
	appTransport = *itr
	return nil
}

// NewClient create a client of GitHub
func NewClient(token string) (*github.Client, error) {
	oauth2Transport := &oauth2.Transport{
		Source: oauth2.StaticTokenSource(
			&oauth2.Token{AccessToken: token},
		),
	}
	transport := &httpcache.Transport{
		Transport:           oauth2Transport,
		Cache:               httpCache,
		MarkCachedResponses: true,
	}
	clientTransport := newInstrumentedTransport(transport)

	if !config.Config.IsGHES() {
		return github.NewClient(newGitHubHTTPClient(clientTransport)), nil
	}

	return github.NewClient(newGitHubHTTPClient(clientTransport)).WithEnterpriseURLs(config.Config.GitHubURL, config.Config.GitHubURL)
}

// NewClientGitHubApps create a client of GitHub using Private Key from GitHub Apps
// header is "Authorization: Bearer YOUR_JWT"
// docs: https://docs.github.com/en/developers/apps/building-github-apps/authenticating-with-github-apps#authenticating-as-a-github-app
func NewClientGitHubApps() (*github.Client, error) {
	if !config.Config.IsGHES() {
		return github.NewClient(newGitHubHTTPClient(newInstrumentedTransport(&appTransport))), nil
	}

	apiEndpoint, err := getAPIEndpoint()
	if err != nil {
		return nil, fmt.Errorf("failed to get GitHub API Endpoint: %w", err)
	}

	itr := appTransport
	itr.BaseURL = apiEndpoint.String()
	return github.NewClient(newGitHubHTTPClient(newInstrumentedTransport(&appTransport))).WithEnterpriseURLs(config.Config.GitHubURL, config.Config.GitHubURL)
}

// NewClientInstallation create a client of GitHub using installation ID from GitHub Apps
// header is "Authorization: token YOUR_INSTALLATION_ACCESS_TOKEN"
// docs: https://docs.github.com/en/developers/apps/building-github-apps/authenticating-with-github-apps#authenticating-as-an-installation
func NewClientInstallation(installationID int64) (*github.Client, error) {
	itr := getInstallationTransport(installationID)

	if !config.Config.IsGHES() {
		return github.NewClient(newGitHubHTTPClient(newInstrumentedTransport(itr))), nil
	}
	apiEndpoint, err := getAPIEndpoint()
	if err != nil {
		return nil, fmt.Errorf("failed to get GitHub API Endpoint: %w", err)
	}
	itr.BaseURL = apiEndpoint.String()
	return github.NewClient(newGitHubHTTPClient(newInstrumentedTransport(itr))).WithEnterpriseURLs(config.Config.GitHubURL, config.Config.GitHubURL)
}

func setInstallationTransport(installationID int64, itr ghinstallation.Transport) {
	installationTransports.Store(installationID, itr)
}

func getInstallationTransport(installationID int64) *ghinstallation.Transport {
	got, found := installationTransports.Load(installationID)
	if !found {
		return generateInstallationTransport(installationID)
	}

	itr, ok := got.(ghinstallation.Transport)
	if !ok {
		return generateInstallationTransport(installationID)
	}
	return &itr
}

func generateInstallationTransport(installationID int64) *ghinstallation.Transport {
	itr := ghinstallation.NewFromAppsTransport(&appTransport, installationID)
	setInstallationTransport(installationID, *itr)
	return itr
}

// CheckSignature check trust installation id from event.
func CheckSignature(installationID int64) error {
	if itr := ghinstallation.NewFromAppsTransport(&appTransport, installationID); itr == nil {
		return fmt.Errorf("failed to create GitHub installation")
	}

	return nil
}

// ExistRunnerReleases check exist of runner file
func ExistRunnerReleases(runnerVersion string) error {
	releasesURL := fmt.Sprintf("https://github.com/actions/runner/releases/tag/%s", runnerVersion)
	client := newGitHubHTTPClient(http.DefaultTransport)
	resp, err := client.Get(releasesURL)
	if err != nil {
		return fmt.Errorf("failed to GET from %s: %w", releasesURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return nil
	} else if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}

	return fmt.Errorf("invalid response code (%d)", resp.StatusCode)
}

// ExistGitHubRepository check exist of GitHub repository
func ExistGitHubRepository(scope string, accessToken string) error {
	repoURL, err := getRepositoryURL(scope)
	if err != nil {
		return fmt.Errorf("failed to get repository url: %w", err)
	}

	client := newGitHubHTTPClient(newInstrumentedTransport(http.DefaultTransport))
	req, err := http.NewRequest(http.MethodGet, repoURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Add("Authorization", fmt.Sprintf("token %s", accessToken))

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to do request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return nil
	} else if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}

	return fmt.Errorf("invalid response code (%d)", resp.StatusCode)
}

func getRepositoryURL(scope string) (string, error) {
	// github.com
	//   => https://api.github.com/repos/:owner/:repo
	//   => https://api.github.com/orgs/:owner
	// GitHub Enterprise Server
	//   => https://{your_ghe_server_url}/api/repos/:owner/:repo
	//   => https://{your_ghe_server_url}/api/orgs/:owner

	s := DetectScope(scope)
	if s == Unknown {
		return "", fmt.Errorf("failed to detect valid scope")
	}

	apiEndpoint, err := getAPIEndpoint()
	if err != nil {
		return "", fmt.Errorf("failed to get API Endpoint: %w", err)
	}

	p := path.Join(apiEndpoint.Path, s.String(), scope)
	apiEndpoint.Path = p

	return apiEndpoint.String(), nil
}

func getAPIEndpoint() (*url.URL, error) {
	var apiEndpoint *url.URL
	if config.Config.IsGHES() {
		u, err := url.Parse(config.Config.GitHubURL)
		if err != nil {
			return nil, fmt.Errorf("failed to parse GHE url: %w", err)
		}

		p := u.Path
		p = path.Join(p, "api", "v3")
		u.Path = p
		apiEndpoint = u
	} else {
		u, err := url.Parse("https://api.github.com")
		if err != nil {
			return nil, fmt.Errorf("failed to parse github.com: %w", err)
		}
		apiEndpoint = u
	}

	return apiEndpoint, nil
}
