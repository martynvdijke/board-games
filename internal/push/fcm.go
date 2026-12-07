package push

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	fcmScope       = "https://www.googleapis.com/auth/firebase.messaging"
	defaultTokenUR = "https://oauth2.googleapis.com/token"
	fcmEndpoint    = "https://fcm.googleapis.com/v1/projects/%s/messages:send"
	// tokenSkew refreshes an access token slightly before Google expires it.
	tokenSkew = 60 * time.Second
)

// ServiceAccount is the subset of a Google service-account JSON file that FCM
// sending needs.
type ServiceAccount struct {
	ProjectID   string `json:"project_id"`
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
}

// ParseServiceAccount validates a service-account JSON document and its RSA
// private key. A malformed key must fail here, not at the first send.
func ParseServiceAccount(raw string) (ServiceAccount, error) {
	var account ServiceAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil {
		return ServiceAccount{}, errors.New("the service account is not valid JSON")
	}
	account.ProjectID = strings.TrimSpace(account.ProjectID)
	account.ClientEmail = strings.TrimSpace(account.ClientEmail)
	account.PrivateKey = strings.TrimSpace(account.PrivateKey)
	account.TokenURI = strings.TrimSpace(account.TokenURI)
	if account.ClientEmail == "" || account.PrivateKey == "" {
		return ServiceAccount{}, errors.New("the service account is missing client_email or private_key")
	}
	block, _ := pem.Decode([]byte(account.PrivateKey))
	if block == nil {
		return ServiceAccount{}, errors.New("the service-account private key is not valid PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return ServiceAccount{}, errors.New("the service-account private key could not be parsed")
	}
	if _, ok := key.(*rsa.PrivateKey); !ok {
		return ServiceAccount{}, errors.New("the service-account private key is not an RSA key")
	}
	if account.TokenURI == "" {
		account.TokenURI = defaultTokenUR
	}
	return account, nil
}

// Notification is one message delivered to every registered device.
type Notification struct {
	Title string
	Body  string
	URL   string
	Data  map[string]string
}

// Result is the outcome for one device token. Permanent marks a token that
// FCM says no longer exists, so the caller should disable it.
type Result struct {
	Token     string
	Err       error
	Permanent bool
}

// OK reports whether delivery succeeded.
func (r Result) OK() bool { return r.Err == nil }

// fcmClient sends messages through FCM HTTP v1 using an OAuth2 access token
// minted from the service account.
type fcmClient struct {
	account  ServiceAccount
	key      *rsa.PrivateKey
	endpoint string
	client   *http.Client

	mu     sync.Mutex
	token  string
	expiry time.Time
}

// newFCMClient builds a sender. projectID wins over the account's own project
// so an operator can correct a copy-paste mistake in the JSON.
func newFCMClient(account ServiceAccount, projectID string, httpClient *http.Client) (*fcmClient, error) {
	block, _ := pem.Decode([]byte(account.PrivateKey))
	if block == nil {
		return nil, errors.New("the service-account private key is not valid PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the service-account private key could not be parsed")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the service-account private key is not an RSA key")
	}
	if projectID == "" {
		projectID = account.ProjectID
	}
	if projectID == "" {
		return nil, errors.New("an FCM project ID is required")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	return &fcmClient{
		account:  account,
		key:      key,
		endpoint: fmt.Sprintf(fcmEndpoint, projectID),
		client:   httpClient,
	}, nil
}

// Send delivers n to each token sequentially and returns one Result per token
// in input order. It never retries.
func (c *fcmClient) Send(ctx context.Context, tokens []string, n Notification) []Result {
	results := make([]Result, 0, len(tokens))
	for _, token := range tokens {
		results = append(results, c.sendOne(ctx, token, n))
	}
	return results
}

func (c *fcmClient) sendOne(ctx context.Context, token string, n Notification) Result {
	res := Result{Token: token}
	if strings.TrimSpace(token) == "" {
		res.Err = errors.New("push: empty FCM token")
		return res
	}

	body, err := json.Marshal(fcmRequest{Message: buildMessage(token, n)})
	if err != nil {
		res.Err = errors.New("push: marshal FCM request")
		return res
	}
	tok, err := c.accessToken(ctx)
	if err != nil {
		res.Err = err
		return res
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		res.Err = errors.New("push: build FCM request")
		return res
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)

	resp, err := c.client.Do(req)
	if err != nil {
		res.Err = errors.New("push: FCM request failed")
		return res
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return res
	}
	permanent, msg := classifyFCM(resp.StatusCode, raw)
	msg = strings.ReplaceAll(msg, token, "[token]")
	res.Err = fmt.Errorf("push: FCM returned %d: %s", resp.StatusCode, msg)
	res.Permanent = permanent
	return res
}

// accessToken returns a cached OAuth2 token, minting a new one when it is
// missing or close to expiry.
func (c *fcmClient) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expiry.Add(-tokenSkew)) {
		return c.token, nil
	}
	token, ttl, err := c.mintToken(ctx)
	if err != nil {
		return "", err
	}
	c.token = token
	c.expiry = time.Now().Add(ttl)
	return token, nil
}

// mintToken exchanges a signed JWT assertion for an access token.
func (c *fcmClient) mintToken(ctx context.Context) (string, time.Duration, error) {
	now := time.Now()
	claims := map[string]any{
		"iss":   c.account.ClientEmail,
		"scope": fcmScope,
		"aud":   c.account.TokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	}
	header := map[string]string{"alg": "RS256", "typ": "JWT"}
	headerJSON, _ := json.Marshal(header)
	claimsJSON, _ := json.Marshal(claims)
	unsigned := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	digest := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", 0, errors.New("push: sign FCM access token")
	}
	assertion := unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)

	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.account.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, errors.New("push: build token request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", 0, errors.New("push: FCM access token unavailable")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var decoded struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
	}
	_ = json.Unmarshal(raw, &decoded)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || decoded.AccessToken == "" {
		if decoded.Error != "" {
			return "", 0, fmt.Errorf("push: FCM access token rejected: %s", decoded.Error)
		}
		return "", 0, fmt.Errorf("push: FCM access token returned %d", resp.StatusCode)
	}
	ttl := time.Duration(decoded.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	return decoded.AccessToken, ttl, nil
}

type fcmNotification struct {
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
}

type fcmAndroid struct {
	Priority     string           `json:"priority,omitempty"`
	Notification *fcmNotification `json:"notification,omitempty"`
}

type fcmMessage struct {
	Token        string            `json:"token"`
	Notification *fcmNotification  `json:"notification,omitempty"`
	Data         map[string]string `json:"data,omitempty"`
	Android      *fcmAndroid       `json:"android,omitempty"`
}

type fcmRequest struct {
	Message fcmMessage `json:"message"`
}

func buildMessage(token string, n Notification) fcmMessage {
	data := make(map[string]string, len(n.Data)+1)
	for k, v := range n.Data {
		data[k] = v
	}
	if n.URL != "" {
		data["url"] = n.URL
	}
	msg := fcmMessage{
		Token:        token,
		Notification: &fcmNotification{Title: n.Title, Body: n.Body},
		Android:      &fcmAndroid{Priority: "high"},
	}
	if len(data) > 0 {
		msg.Data = data
	}
	return msg
}

type fcmErrorEnvelope struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

// classifyFCM maps an FCM response to (permanent, readable message).
func classifyFCM(status int, body []byte) (permanent bool, message string) {
	message = http.StatusText(status)
	if message == "" {
		message = "unexpected response"
	}
	var env fcmErrorEnvelope
	if err := json.Unmarshal(body, &env); err == nil && env.Error.Message != "" {
		message = env.Error.Message
	}
	if status < 200 || status >= 300 {
		switch {
		case status == http.StatusNotFound:
			return true, message
		case env.Error.Status == "NOT_FOUND" || env.Error.Status == "UNREGISTERED":
			return true, message
		case env.Error.Status == "INVALID_ARGUMENT" && strings.Contains(strings.ToLower(message), "registration token"):
			return true, message
		}
	}
	return false, message
}
