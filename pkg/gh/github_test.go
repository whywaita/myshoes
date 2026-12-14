package gh

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whywaita/myshoes/pkg/config"
)

type trackedResponseBody struct {
	io.Reader
	closed bool
}

func (body *trackedResponseBody) Close() error {
	body.closed = true
	return nil
}

func TestExistGitHubResources(t *testing.T) {
	originalTransport := http.DefaultTransport
	originalURL := config.Config.GitHubURL
	t.Cleanup(func() {
		http.DefaultTransport = originalTransport
		config.Config.GitHubURL = originalURL
	})
	config.Config.GitHubURL = "https://github.com"

	const token = "synthetic-token"
	checks := []struct {
		name, url, authorization string
		check                    func() error
	}{
		{
			name:  "runner release",
			url:   "https://github.com/actions/runner/releases/tag/v2.330.0",
			check: func() error { return ExistRunnerReleases("v2.330.0") },
		},
		{
			name:          "repository",
			url:           "https://api.github.com/repos/org/repo",
			authorization: "token " + token,
			check:         func() error { return ExistGitHubRepository("org/repo", token) },
		},
	}
	transportErr := errors.New("temporary transport failure")
	responses := []struct {
		name      string
		status    int
		transport error
		wantErr   error
		wantText  string
	}{
		{name: "found", status: http.StatusOK},
		{name: "not found", status: http.StatusNotFound, wantErr: ErrNotFound},
		{name: "server error", status: http.StatusServiceUnavailable, wantText: "invalid response code (503)"},
		{name: "transport error", transport: transportErr, wantErr: transportErr},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			for _, response := range responses {
				t.Run(response.name, func(t *testing.T) {
					stub := &stubTransport{err: response.transport}
					body := &trackedResponseBody{Reader: strings.NewReader("test body")}
					if response.transport == nil {
						stub.resp = &http.Response{StatusCode: response.status, Body: body}
					}
					http.DefaultTransport = stub

					err := check.check()
					if response.wantText != "" {
						if err == nil || !strings.Contains(err.Error(), response.wantText) {
							t.Errorf("error = %v, want %q", err, response.wantText)
						}
					} else if !errors.Is(err, response.wantErr) {
						t.Errorf("error = %v, want %v", err, response.wantErr)
					}
					if stub.resp == nil {
						return
					}
					if !body.closed {
						t.Error("response body was not closed")
					}
					req := stub.resp.Request
					if req == nil || req.Method != http.MethodGet || req.URL.String() != check.url {
						t.Fatalf("request = %v, want GET %s", req, check.url)
					}
					if got := req.Header.Get("Authorization"); got != check.authorization {
						t.Errorf("authorization = %q, want %q", got, check.authorization)
					}
					deadline, hasDeadline := req.Context().Deadline()
					if !hasDeadline || time.Until(deadline) > githubHTTPClientTimeout {
						t.Errorf("request deadline = %v, want a timeout no longer than %s", deadline, githubHTTPClientTimeout)
					}
				})
			}
		})
	}
}

func TestDetectScope(t *testing.T) {
	tests := []struct {
		input string
		want  Scope
	}{
		{
			input: "org/repo",
			want:  Repository,
		},
		{
			input: "org",
			want:  Organization,
		},
		{
			input: "org/repo/whats",
			want:  Unknown,
		},
		{
			input: "https://github.com/octocat/Spoon-Knife",
			want:  Unknown,
		},
	}

	for _, test := range tests {
		got := DetectScope(test.input)

		if got != test.want {
			t.Fatalf("want %+v, but got %+v", test.want, got)
		}
	}
}

type TestGetRepositoryURLInput struct {
	scope     string
	gheDomain string
}

func TestGetRepositoryURL(t *testing.T) {
	tests := []struct {
		input TestGetRepositoryURLInput
		want  string
		err   error
	}{
		{
			input: TestGetRepositoryURLInput{
				scope:     "org/repo",
				gheDomain: "",
			},
			want: "https://api.github.com/repos/org/repo",
			err:  nil,
		},
		{
			input: TestGetRepositoryURLInput{
				scope:     "org",
				gheDomain: "",
			},
			want: "https://api.github.com/orgs/org",
			err:  nil,
		},
		{
			input: TestGetRepositoryURLInput{
				scope:     "org/repo",
				gheDomain: "https://github-enterprise.example.com",
			},
			want: "https://github-enterprise.example.com/api/v3/repos/org/repo",
			err:  nil,
		},
		{
			input: TestGetRepositoryURLInput{
				scope:     "org",
				gheDomain: "https://github-enterprise.example.com",
			},
			want: "https://github-enterprise.example.com/api/v3/orgs/org",
			err:  nil,
		},
		{
			input: TestGetRepositoryURLInput{
				scope:     "org/repo",
				gheDomain: "https://github-enterprise.example.com/",
			},
			want: "https://github-enterprise.example.com/api/v3/repos/org/repo",
			err:  nil,
		},
		{
			input: TestGetRepositoryURLInput{
				scope:     "org/repo",
				gheDomain: "https://github-enterprise.example.com/github",
			},
			want: "https://github-enterprise.example.com/github/api/v3/repos/org/repo",
			err:  nil,
		},
	}

	for _, test := range tests {
		f := func() {
			if test.input.gheDomain != "" {
				t.Setenv("GITHUB_URL", test.input.gheDomain)
				defer os.Unsetenv("GITHUB_URL")
			}

			config.LoadWithDefault()

			got, err := getRepositoryURL(test.input.scope)
			if err != test.err {
				t.Fatalf("getRepositoryURL want err %+v, but return err %+v", test.err, err)
			}

			if got != test.want {
				t.Fatalf("want %s, but got %s", test.want, got)
			}
		}
		f()
	}
}
