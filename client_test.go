package indrava

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestClient(t *testing.T, h http.HandlerFunc, opts ...Option) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := NewClient("secret", append([]Option{WithBaseURL(srv.URL + "/")}, opts...)...)
	c.sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

func TestEveryOperationHasAMethod(t *testing.T) {
	if len(operations) != 689 {
		t.Fatalf("operations = %d", len(operations))
	}
}

func TestBuildRequest(t *testing.T) {
	m, p, b, err := buildRequest("posts.get", map[string]any{"id": "a/b"})
	if err != nil || m != "GET" || p != "/posts/a%2Fb" || b != nil {
		t.Fatalf("%v %v %s %v", m, p, b, err)
	}
	_, p, _, _ = buildRequest("posts.list", &PostsListInput{Status: []string{"draft", "failed"}, Limit: Ptr(5)})
	if !strings.Contains(p, "status%5B%5D=draft") || !strings.Contains(p, "limit=5") {
		t.Fatal(p)
	}
	_, _, b, _ = buildRequest("posts.save", PostsSaveInput{Action: "draft", Parts: []map[string]any{{"text": "x"}}, Targets: []map[string]any{}})
	if !strings.Contains(string(b), `"action":"draft"`) {
		t.Fatal(string(b))
	}
	if _, _, _, err := buildRequest("posts.get", map[string]any{}); err == nil {
		t.Fatal("a missing path parameter must fail")
	}
	if _, _, _, err := buildRequest("nope.nope", nil); err == nil {
		t.Fatal("an unknown operation must fail")
	}
}

func TestCallSendsBearerJSONAndIdempotencyKey(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/posts" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer secret" ||
			r.Header.Get("Idempotency-Key") != "k" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("bad request %s %s %v", r.Method, r.URL, r.Header)
		}
		io.WriteString(w, `{"id":"p1"}`)
	})
	out, err := c.PostsSave(context.Background(), PostsSaveInput{Action: "draft", Parts: []map[string]any{{"text": "x"}}, Targets: []map[string]any{}}, WithIdempotencyKey("k"))
	if err != nil || out.(map[string]any)["id"] != "p1" {
		t.Fatalf("%v %v", out, err)
	}
}

func TestKeyFromEnvironment(t *testing.T) {
	t.Setenv("INDRAVA_API_KEY", "envkey")
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"auth":"`+r.Header.Get("Authorization")+`"}`)
	})
	c.apiKey = NewClient("").apiKey
	out, _ := c.InfoMe(context.Background())
	if out.(map[string]any)["auth"] != "Bearer envkey" {
		t.Fatal(out)
	}
	t.Setenv("INDRAVA_API_KEY", "")
	if _, err := NewClient("").InfoMe(context.Background()); err == nil {
		t.Fatal("no key must fail")
	}
}

func TestErrorCarriesStatusCodeAndBody(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, `{"code":"FORBIDDEN","message":"no"}`)
	})
	_, err := c.InfoMe(context.Background())
	var e *Error
	if !errors.As(err, &e) || e.Status != 403 || e.Code != "FORBIDDEN" || e.Message != "no" || !strings.Contains(string(e.Body), "FORBIDDEN") {
		t.Fatalf("%#v", err)
	}
}

func TestRetriesA429AfterRetryAfter(t *testing.T) {
	var n atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return
		}
		io.WriteString(w, `{"id":"me"}`)
	})
	var waited time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { waited = d; return nil }
	if _, err := c.InfoMe(context.Background()); err != nil || waited != 7*time.Second || n.Load() != 2 {
		t.Fatalf("%v %v %d", err, waited, n.Load())
	}
}

func TestGivesUpAfterMaxRetries(t *testing.T) {
	var n atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(429)
	}, WithMaxRetries(1))
	_, err := c.InfoMe(context.Background())
	var e *Error
	if !errors.As(err, &e) || e.Status != 429 || e.RetryAfter != time.Second || n.Load() != 2 {
		t.Fatalf("%v %d", err, n.Load())
	}
}

func TestTextAnswer(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "a,b\n1,2") })
	var s string
	if err := c.Call(context.Background(), "posts.export", nil, &s); err != nil || s != "a,b\n1,2" {
		t.Fatalf("%q %v", s, err)
	}
}

func TestPagesFollowTheCursor(t *testing.T) {
	var cursors []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		cursors = append(cursors, r.URL.Query().Get("cursor"))
		if r.URL.Query().Get("cursor") == "" {
			io.WriteString(w, `[{"id":"a"},{"id":"b"}]`)
		} else {
			io.WriteString(w, `[{"id":"c"}]`)
		}
	})
	var ids []string
	for item, err := range c.Pages(context.Background(), "posts.list", map[string]any{"limit": 2}) {
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item["id"].(string))
	}
	if strings.Join(ids, "") != "abc" || cursors[1] != "b" {
		t.Fatal(ids, cursors)
	}
}

func TestUpload(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() != "/media/upload?clientId=c+1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			t.Errorf("bad upload %s", r.URL)
		}
		f, h, err := r.FormFile("file")
		if err != nil || h.Filename != "a.png" {
			t.Errorf("file %v %v", h, err)
			return
		}
		b, _ := io.ReadAll(f)
		io.WriteString(w, `{"id":"m1","size":`+strconv.Itoa(len(b))+`}`)
	})
	out, err := c.Upload(context.Background(), "a.png", strings.NewReader("data"), "image/png", "c 1")
	if err != nil || out["id"] != "m1" || out["size"] != float64(4) {
		t.Fatalf("%v %v", out, err)
	}
}

func TestVerifyWebhook(t *testing.T) {
	key := []byte("topsecretkey")
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	body := []byte(`{"type":"post.failed"}`)
	now := time.Unix(1_800_000_000, 0)
	mac := hmac.New(sha256.New, key)
	mac.Write(append([]byte("msg_1.1800000000."), body...))
	h := http.Header{}
	h.Set("Webhook-Id", "msg_1")
	h.Set("Webhook-Timestamp", "1800000000")
	h.Set("Webhook-Signature", "v1,AAAA v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	if err := VerifyWebhookAt(secret, body, h, 5*time.Minute, now); err != nil {
		t.Fatal(err)
	}
	if err := VerifyWebhookAt(secret, append(body, ' '), h, 5*time.Minute, now); !errors.Is(err, ErrWebhook) {
		t.Fatal("a changed body must fail")
	}
	if err := VerifyWebhookAt(secret, body, h, 5*time.Minute, now.Add(time.Hour)); !errors.Is(err, ErrWebhook) {
		t.Fatal("an old delivery must fail")
	}
	if err := VerifyWebhookAt(secret, body, http.Header{}, 5*time.Minute, now); !errors.Is(err, ErrWebhook) {
		t.Fatal("missing headers must fail")
	}
}

func TestWebhookVector(t *testing.T) {
	secret, body, now := "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", []byte(`{"test": 2432232314}`), time.Unix(1614265330, 0)
	h := http.Header{}
	h.Set("Webhook-Id", "msg_p5jXN8AQM9LWM0D4loKWxJek")
	h.Set("Webhook-Timestamp", "1614265330")
	sig := "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
	for _, s := range []string{sig, "v1,AAAA " + sig} {
		h.Set("Webhook-Signature", s)
		if err := VerifyWebhookAt(secret, body, h, 5*time.Minute, now); err != nil {
			t.Fatal(s, err)
		}
	}
	if VerifyWebhookAt(secret, []byte(`{"test": 2432232315}`), h, 5*time.Minute, now) == nil {
		t.Fatal("a wrong body must fail")
	}
	if VerifyWebhookAt(secret, body, h, 5*time.Minute, now.Add(301*time.Second)) == nil {
		t.Fatal("a stale timestamp must fail")
	}
	h.Del("Webhook-Signature")
	if VerifyWebhookAt(secret, body, h, 5*time.Minute, now) == nil {
		t.Fatal("a missing header must fail")
	}
}

func TestEventDecode(t *testing.T) {
	var e Event
	if err := json.Unmarshal([]byte(`{"id":"evt_1","type":"target.failed","timestamp":"2026-12-11T00:00:00Z","organization_id":"org_1","data":{"postId":"p","targetId":"t","channelId":"c","error":"no","retriable":false}}`), &e); err != nil {
		t.Fatal(err)
	}
	d, err := e.Decode()
	f, ok := d.(*TargetFailedData)
	if err != nil || !ok || f.PostID != "p" || f.Retriable == nil || *f.Retriable || f.ErrorCode != nil {
		t.Fatalf("%#v %v", d, err)
	}
}
