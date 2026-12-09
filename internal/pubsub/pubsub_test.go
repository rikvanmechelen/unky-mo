package pubsub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mocks "github.com/rvanmech/unky-mo/internal/exec/mocks"
	"go.uber.org/mock/gomock"
)

func TestPullAndAck(t *testing.T) {
	var acked []string
	tokens := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Method != http.MethodPost {
			t.Errorf("request %s %s auth %q", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/v1/projects/p/subscriptions/s:pull":
			if body["maxMessages"] != float64(10) {
				t.Errorf("maxMessages %v", body["maxMessages"])
			}
			_, _ = w.Write([]byte(`{"receivedMessages":[
				{"ackId":"a1","message":{"data":"` + base64.StdEncoding.EncodeToString([]byte(`{"v":1}`)) + `","messageId":"m1","attributes":{"mo_ts":"1"}}},
				{"ackId":"a2","message":{"data":"!!","messageId":"m2"}}]}`))
		case "/v1/projects/p/subscriptions/s:acknowledge":
			for _, id := range body["ackIds"].([]any) {
				acked = append(acked, id.(string))
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	c := New("projects/p/subscriptions/s", func(context.Context) (string, time.Time, error) {
		tokens++
		return "tok", time.Now().Add(time.Hour), nil
	})
	c.Endpoint = srv.URL
	msgs, err := c.Pull(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || string(msgs[0].Data) != `{"v":1}` || msgs[0].Attributes["mo_ts"] != "1" || msgs[0].AckID != "a1" {
		t.Errorf("messages: %+v", msgs)
	}
	if msgs[1].Data != nil {
		t.Errorf("undecodable data kept: %q", msgs[1].Data)
	}
	if err := c.Ack(context.Background(), []string{"a1", "a2"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(acked, ",") != "a1,a2" {
		t.Errorf("acked %v", acked)
	}
	if tokens != 1 {
		t.Errorf("token fetched %d times, want once while valid", tokens)
	}
	if err := c.Ack(context.Background(), nil); err != nil {
		t.Errorf("empty ack: %v", err)
	}
}

func TestErrorsAndTokenRefresh(t *testing.T) {
	status := http.StatusUnauthorized
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte("denied\nmore"))
	}))
	defer srv.Close()
	tokens := 0
	c := New("projects/p/subscriptions/s", func(context.Context) (string, time.Time, error) {
		tokens++
		return "tok", time.Now().Add(time.Hour), nil
	})
	c.Endpoint = srv.URL
	_, err := c.Pull(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "more") {
		t.Errorf("error: %v", err)
	}
	status = http.StatusForbidden
	_, _ = c.Pull(context.Background(), 1)
	if tokens != 2 {
		t.Errorf("a 401 didn't refetch the token (%d fetches)", tokens)
	}

	failing := New("projects/p/subscriptions/s", func(context.Context) (string, time.Time, error) {
		return "", time.Time{}, errors.New("no creds")
	})
	failing.Endpoint = srv.URL
	if _, err := failing.Pull(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "no creds") {
		t.Errorf("token error: %v", err)
	}
}

func TestMetadataToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"vm-tok","expires_in":3599,"token_type":"Bearer"}`))
	}))
	defer srv.Close()
	tok, exp, err := MetadataToken(srv.Client(), srv.URL)(context.Background())
	if err != nil || tok != "vm-tok" || time.Until(exp) < 59*time.Minute {
		t.Errorf("got %q %v %v", tok, exp, err)
	}
}

func TestGcloudToken(t *testing.T) {
	ctrl := gomock.NewController(t)
	cmd := mocks.NewMockCommander(ctrl)
	cmd.EXPECT().Output(gomock.Any(), "", "gcloud", "auth", "print-access-token").Return([]byte("user-tok\n"), nil, nil)
	tok, _, err := GcloudToken(cmd)(context.Background())
	if err != nil || tok != "user-tok" {
		t.Errorf("got %q %v", tok, err)
	}
	cmd.EXPECT().Output(gomock.Any(), "", "gcloud", "auth", "print-access-token").Return(nil, []byte("not logged in"), errors.New("exit 1"))
	if _, _, err := GcloudToken(cmd)(context.Background()); err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Errorf("error: %v", err)
	}
}
