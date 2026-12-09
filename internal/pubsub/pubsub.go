// Package pubsub pulls and acknowledges messages on a Google Cloud Pub/Sub
// subscription over its REST API: two POSTs and an access token, so mo
// needs no Google SDK. The token comes from the GCE metadata server when
// mo runs on a VM, else from `gcloud auth print-access-token`.
package pubsub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	moexec "github.com/rvanmech/unky-mo/internal/exec"
)

// Message is one pulled message.
type Message struct {
	AckID      string
	ID         string
	Data       []byte
	Attributes map[string]string
}

// TokenSource returns an OAuth access token and when it expires.
type TokenSource func(ctx context.Context) (token string, expiry time.Time, err error)

// Client pulls from one subscription.
type Client struct {
	Subscription string // "projects/<p>/subscriptions/<s>"
	Endpoint     string // default https://pubsub.googleapis.com
	HTTP         *http.Client
	Token        TokenSource

	mu     sync.Mutex
	token  string
	expiry time.Time
}

// maxResponse bounds a pull's response body: ten messages of at most a
// few KB each, base64'd, with room to spare.
const maxResponse = 4 << 20

// New is a client for subscription using tokens from source.
func New(subscription string, source TokenSource) *Client {
	return &Client{
		Subscription: subscription,
		Endpoint:     "https://pubsub.googleapis.com",
		HTTP:         &http.Client{Timeout: 90 * time.Second},
		Token:        source,
	}
}

// Pull waits for up to max messages (the server answers when some arrive,
// or empty after a while).
func (c *Client) Pull(ctx context.Context, max int) ([]Message, error) {
	var resp struct {
		ReceivedMessages []struct {
			AckID   string `json:"ackId"`
			Message struct {
				Data        string            `json:"data"`
				MessageID   string            `json:"messageId"`
				Attributes  map[string]string `json:"attributes"`
				PublishTime string            `json:"publishTime"`
			} `json:"message"`
		} `json:"receivedMessages"`
	}
	if err := c.post(ctx, ":pull", map[string]any{"maxMessages": max}, &resp); err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(resp.ReceivedMessages))
	for _, rm := range resp.ReceivedMessages {
		data, err := base64.StdEncoding.DecodeString(rm.Message.Data)
		if err != nil {
			data = nil // acked and dropped by the caller as malformed
		}
		out = append(out, Message{AckID: rm.AckID, ID: rm.Message.MessageID, Data: data, Attributes: rm.Message.Attributes})
	}
	return out, nil
}

// Ack acknowledges messages so they aren't delivered again.
func (c *Client) Ack(ctx context.Context, ackIDs []string) error {
	if len(ackIDs) == 0 {
		return nil
	}
	return c.post(ctx, ":acknowledge", map[string]any{"ackIds": ackIDs}, nil)
}

func (c *Client) post(ctx context.Context, verb string, body any, out any) error {
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint+"/v1/"+c.Subscription+verb, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusUnauthorized {
		c.mu.Lock()
		c.token = "" // refetch next time
		c.mu.Unlock()
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("pubsub %s: %s: %s", strings.TrimPrefix(verb, ":"), res.Status, firstLine(data))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Until(c.expiry) > time.Minute {
		return c.token, nil
	}
	token, expiry, err := c.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("access token: %w", err)
	}
	c.token, c.expiry = token, expiry
	return token, nil
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// MetadataURL is the GCE metadata server's token endpoint.
const MetadataURL = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"

// MetadataToken reads the VM service account's token from url.
func MetadataToken(client *http.Client, url string) TokenSource {
	return func(ctx context.Context) (string, time.Time, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return "", time.Time{}, err
		}
		req.Header.Set("Metadata-Flavor", "Google")
		res, err := client.Do(req)
		if err != nil {
			return "", time.Time{}, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return "", time.Time{}, fmt.Errorf("metadata server: %s", res.Status)
		}
		var tok struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
		}
		if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&tok); err != nil {
			return "", time.Time{}, err
		}
		if tok.AccessToken == "" {
			return "", time.Time{}, errors.New("metadata server returned no token")
		}
		return tok.AccessToken, time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second), nil
	}
}

// GcloudToken asks the gcloud CLI for the user's token. gcloud's tokens
// last an hour; it's asked again after 45 minutes.
func GcloudToken(cmd moexec.Commander) TokenSource {
	return func(ctx context.Context) (string, time.Time, error) {
		out, stderr, err := cmd.Output(ctx, "", "gcloud", "auth", "print-access-token")
		if err != nil {
			return "", time.Time{}, fmt.Errorf("gcloud auth print-access-token: %v: %s", err, firstLine(stderr))
		}
		tok := strings.TrimSpace(string(out))
		if tok == "" {
			return "", time.Time{}, errors.New("gcloud printed no token")
		}
		return tok, time.Now().Add(45 * time.Minute), nil
	}
}

// DefaultToken tries the metadata server first (a short timeout, since off
// GCE the name doesn't resolve or nothing answers), then gcloud. The choice
// is made once, on the first success.
func DefaultToken(cmd moexec.Commander) TokenSource {
	meta := MetadataToken(&http.Client{Timeout: 3 * time.Second}, MetadataURL)
	gcloud := GcloudToken(cmd)
	var chosen TokenSource
	var mu sync.Mutex
	return func(ctx context.Context) (string, time.Time, error) {
		mu.Lock()
		src := chosen
		mu.Unlock()
		if src != nil {
			return src(ctx)
		}
		if tok, exp, err := meta(ctx); err == nil {
			mu.Lock()
			chosen = meta
			mu.Unlock()
			return tok, exp, nil
		}
		tok, exp, err := gcloud(ctx)
		if err == nil {
			mu.Lock()
			chosen = gcloud
			mu.Unlock()
		}
		return tok, exp, err
	}
}
