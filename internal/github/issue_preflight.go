package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const issueProbeAPI = "https://api.github.com"

var probeRepository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}/[A-Za-z0-9_.-]{1,100}$`)

// IssueReadEvidence identifies the observed snapshot without disclosing the issue text.
type IssueReadEvidence struct {
	AppID          int64  `json:"appId,omitempty"`
	AppClientID    string `json:"appClientId,omitempty"`
	InstallationID int64  `json:"installationId"`
	RepositoryID   int64  `json:"repositoryId"`
	Repository     string `json:"repository"`
	IssueID        int64  `json:"issueId"`
	Number         int64  `json:"number"`
	HTMLURL        string `json:"htmlUrl"`
	SnapshotSHA256 string `json:"snapshotSHA256"`
}

// PreflightIssue uses only GitHub App credentials and a short-lived installation
// token restricted to the requested repository. The destination is fixed.
func PreflightIssue(ctx context.Context, repository string, repoID, number int64, jwtInput io.Reader) (*IssueReadEvidence, error) {
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	return preflightIssue(ctx, transport, repository, repoID, number, jwtInput)
}

func preflightIssue(ctx context.Context, transport http.RoundTripper, repository string, repoID, number int64, jwtInput io.Reader) (*IssueReadEvidence, error) {
	_, name, _ := strings.Cut(repository, "/")
	if repoID < 1 || number < 1 || !probeRepository.MatchString(repository) || name == "." || name == ".." {
		return nil, errors.New("specify a GitHub owner/name, a positive repository ID and a positive issue number")
	}
	appIssuer := os.Getenv("GITHUB_APP_ID")
	appID, appErr := strconv.ParseInt(appIssuer, 10, 64)
	var appClientID string
	if appErr != nil || appID < 1 || appIssuer != strconv.FormatInt(appID, 10) {
		// GitHub also accepts an App client ID as a string issuer. External
		// signing can supply that form without changing the numeric PEM path.
		if jwtInput == nil || !probeAppClientID.MatchString(appIssuer) {
			return nil, errors.New("a valid GitHub App ID is required")
		}
		appID, appClientID = 0, appIssuer
	}
	installationID, instErr := strconv.ParseInt(os.Getenv("GITHUB_APP_INSTALLATION_ID"), 10, 64)
	if instErr != nil || installationID < 1 {
		return nil, errors.New("a positive GitHub App installation ID is required")
	}
	installation := strconv.FormatInt(installationID, 10)
	jwt, err := preflightAppJWT(appIssuer, installation, jwtInput, time.Now())
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	token, err := issueReadToken(ctx, client, installation, repoID, jwt)
	if err != nil {
		return nil, err
	}
	var repo RepositorySummary
	if err := probeAPIRequest(ctx, client, http.MethodGet, "/repositories/"+strconv.FormatInt(repoID, 10), token, nil, http.StatusOK, &repo); err != nil {
		return nil, err
	}
	if repo.ID != repoID || !probeRepository.MatchString(repo.FullName) || !strings.EqualFold(repo.FullName, repository) {
		return nil, errors.New("GitHub repository identity differs from the requested target")
	}
	repoPath := "/repos/" + repo.FullName
	issuePath := "/issues/" + strconv.FormatInt(number, 10)
	var issue struct {
		ID            int64           `json:"id"`
		Number        int64           `json:"number"`
		Title         *string         `json:"title"`
		Body          json.RawMessage `json:"body"`
		State         string          `json:"state"`
		URL           string          `json:"url"`
		HTMLURL       string          `json:"html_url"`
		RepositoryURL string          `json:"repository_url"`
		UpdatedAt     time.Time       `json:"updated_at"`
		PullRequest   json.RawMessage `json:"pull_request"`
	}
	if err := probeAPIRequest(ctx, client, http.MethodGet, repoPath+issuePath, token, nil, http.StatusOK, &issue); err != nil {
		return nil, err
	}
	if issue.ID < 1 || issue.Number != number || issue.PullRequest != nil ||
		issue.URL != issueProbeAPI+repoPath+issuePath || issue.RepositoryURL != issueProbeAPI+repoPath ||
		issue.HTMLURL != "https://github.com/"+repo.FullName+issuePath {
		return nil, errors.New("GitHub response is not the requested repository issue")
	}
	var body *string // GitHub returns null for an issue without a body.
	if issue.Title == nil || *issue.Title == "" || json.Unmarshal(issue.Body, &body) != nil || issue.UpdatedAt.IsZero() || (issue.State != "open" && issue.State != "closed") {
		return nil, errors.New("incomplete GitHub issue snapshot")
	}
	// Hash a fixed, versioned JSON encoding. Key order, whitespace and the
	// timestamp spelling in the upstream response do not change the digest.
	snapshot := struct {
		Schema       string    `json:"schema"`
		RepositoryID int64     `json:"repositoryId"`
		IssueID      int64     `json:"issueId"`
		Number       int64     `json:"number"`
		Title        string    `json:"title"`
		Body         *string   `json:"body"`
		State        string    `json:"state"`
		UpdatedAt    time.Time `json:"updatedAt"`
	}{"arun.github.issue.v1", repoID, issue.ID, number, *issue.Title, body, issue.State, issue.UpdatedAt.UTC()}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return nil, errors.New("could not encode GitHub issue snapshot")
	}
	digest := sha256.Sum256(data)
	return &IssueReadEvidence{AppID: appID, AppClientID: appClientID, InstallationID: installationID, RepositoryID: repoID, Repository: repo.FullName,
		IssueID: issue.ID, Number: number, HTMLURL: issue.HTMLURL, SnapshotSHA256: hex.EncodeToString(digest[:])}, nil
}

var probeAppClientID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{1,63}$`)

func preflightAppJWT(issuer, installation string, input io.Reader, now time.Time) (string, error) {
	if input == nil {
		signer, err := NewAppInstallationTokenProvider(&AppConfig{AppID: issuer, InstallationID: installation,
			PrivateKeyPEM: os.Getenv("GITHUB_APP_PRIVATE_KEY"), PrivateKeyFile: os.Getenv("GITHUB_APP_PRIVATE_KEY_FILE")})
		if err != nil {
			return "", err
		}
		return signer.jwt(now)
	}
	const maxJWT = 8192
	invalid := errors.New("stdin must contain one current short-lived RS256 GitHub App JWT for the configured App")
	raw, err := io.ReadAll(io.LimitReader(input, maxJWT+1))
	if err != nil || len(raw) > maxJWT {
		return "", invalid
	}
	token := strings.TrimSpace(string(raw))
	parts := strings.Split(token, ".")
	if len(parts) != 3 || strings.ContainsAny(token, " \t\r\n") {
		return "", invalid
	}
	decode := base64.RawURLEncoding.Strict().DecodeString
	head, err := decode(parts[0])
	var header struct {
		Alg string `json:"alg"`
	}
	if err != nil || json.Unmarshal(head, &header) != nil || header.Alg != "RS256" {
		return "", invalid
	}
	data, err := decode(parts[1])
	var claims struct {
		Issuer json.RawMessage `json:"iss"`
		Issued int64           `json:"iat"`
		Expiry int64           `json:"exp"`
	}
	if err != nil || json.Unmarshal(data, &claims) != nil || claims.Issued < now.Add(-11*time.Minute).Unix() ||
		claims.Issued > now.Unix() || claims.Expiry <= now.Unix() || claims.Expiry > now.Add(10*time.Minute).Unix() || claims.Expiry-claims.Issued > 660 {
		return "", invalid
	}
	var textIssuer string
	if json.Unmarshal(claims.Issuer, &textIssuer) != nil {
		textIssuer = string(claims.Issuer)
	}
	sig, err := decode(parts[2])
	if textIssuer != issuer || err != nil || len(sig) < 256 {
		return "", invalid
	}
	// GitHub authenticates the signature in the exchange; no private or
	// public signing key is needed in this process for stdin mode.
	return token, nil
}

func issueReadToken(ctx context.Context, client *http.Client, installation string, repoID int64, jwt string) (string, error) {
	scope := struct {
		Repositories []int64           `json:"repository_ids"`
		Permissions  map[string]string `json:"permissions"`
	}{[]int64{repoID}, map[string]string{"issues": "read"}}
	payload, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	var grant struct {
		Token        string               `json:"token"`
		Expires      time.Time            `json:"expires_at"`
		Permissions  map[string]string    `json:"permissions"`
		Selection    string               `json:"repository_selection"`
		Repositories *[]RepositorySummary `json:"repositories"`
	}
	if err := probeAPIRequest(ctx, client, http.MethodPost, "/app/installations/"+installation+"/access_tokens", jwt, bytes.NewReader(payload), http.StatusCreated, &grant); err != nil {
		return "", err
	}
	if grant.Token == "" || !time.Now().Before(grant.Expires) || grant.Permissions["issues"] != "read" || (grant.Selection != "" && grant.Selection != "selected") {
		return "", errors.New("GitHub did not grant a current repository-scoped issue read token")
	}
	for permission, access := range grant.Permissions {
		if (permission != "issues" && permission != "metadata") || access != "read" {
			return "", errors.New("GitHub returned permissions outside issue-read scope")
		}
	}
	if grant.Repositories != nil {
		repositories := *grant.Repositories
		if len(repositories) != 1 || repositories[0].ID != repoID {
			return "", errors.New("GitHub returned a different repository scope")
		}
	}
	return grant.Token, nil
}

func probeAPIRequest(ctx context.Context, client *http.Client, method, path, bearer string, body io.Reader, expected int, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, issueProbeAPI+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("GitHub issue preflight request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != expected {
		return fmt.Errorf("GitHub %s %s returned HTTP %d", method, path, resp.StatusCode)
	}
	const maxResponse = 2 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(b) > maxResponse || json.Unmarshal(b, out) != nil {
		return errors.New("invalid GitHub issue preflight response")
	}
	return nil
}
