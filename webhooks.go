package indrava

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrWebhook is returned (wrapped) when a webhook delivery cannot be verified.
var ErrWebhook = errors.New("indrava: webhook verification failed")

// VerifyWebhook checks a delivery signed with Standard Webhooks, allowing 5 minutes of clock skew.
// body must be the raw request body, not re-serialised JSON.
func VerifyWebhook(secret string, body []byte, h http.Header) error {
	return VerifyWebhookAt(secret, body, h, 5*time.Minute, time.Now())
}

// VerifyWebhookAt is VerifyWebhook with your own tolerance and clock.
func VerifyWebhookAt(secret string, body []byte, h http.Header, tolerance time.Duration, now time.Time) error {
	id, ts, given := h.Get("Webhook-Id"), h.Get("Webhook-Timestamp"), h.Get("Webhook-Signature")
	if id == "" || ts == "" || given == "" {
		return errors.Join(ErrWebhook, errors.New("missing webhook headers"))
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.Join(ErrWebhook, errors.New("bad timestamp"))
	}
	if d := now.Sub(time.Unix(sec, 0)); d > tolerance || -d > tolerance {
		return errors.Join(ErrWebhook, errors.New("timestamp outside the tolerance"))
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		return errors.Join(ErrWebhook, errors.New("bad secret"))
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + ts + "."))
	mac.Write(body)
	expected := mac.Sum(nil)
	for _, part := range strings.Fields(given) { // several are listed while a secret is rotated
		version, value, _ := strings.Cut(part, ",")
		if sig, err := base64.StdEncoding.DecodeString(value); version == "v1" && err == nil && hmac.Equal(sig, expected) {
			return nil
		}
	}
	return errors.Join(ErrWebhook, errors.New("no signature matches"))
}

// Event is a webhook delivery: Type says which *<Type>Data Decode returns.
type Event struct {
	ID             string          `json:"id"`
	Type           EventType       `json:"type"`
	Timestamp      string          `json:"timestamp"`
	OrganizationID string          `json:"organization_id"`
	Data           json.RawMessage `json:"data"`
}

// ParseWebhook verifies a delivery like VerifyWebhook, then parses its envelope.
func ParseWebhook(secret string, body []byte, h http.Header) (Event, error) {
	var e Event
	if err := VerifyWebhook(secret, body, h); err != nil {
		return e, err
	}
	err := json.Unmarshal(body, &e)
	return e, err
}

// Decode parses Data into the type's struct, e.g. *PostPublishedData for EventPostPublished.
// An event type this version does not know decodes to map[string]any.
func (e Event) Decode() (any, error) {
	if newData, ok := eventData[e.Type]; ok {
		out := newData()
		return out, json.Unmarshal(e.Data, out)
	}
	var out map[string]any
	return out, json.Unmarshal(e.Data, &out)
}
