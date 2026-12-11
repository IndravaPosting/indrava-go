package indrava

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestPagesUseXNextCursor(t *testing.T) {
	var cursors []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		cursors = append(cursors, r.URL.Query().Get("cursor"))
		if r.URL.Query().Get("cursor") == "" {
			w.Header().Set("X-Next-Cursor", "k9")
			io.WriteString(w, `[{"id":"a"}]`) // short page, but the server says there is more
		} else {
			io.WriteString(w, `[{"id":"b"}]`)
		}
	})
	var ids []string
	for item, err := range c.Pages(context.Background(), "posts.list", map[string]any{"limit": 2}) {
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item["id"].(string))
	}
	if strings.Join(ids, "") != "ab" || cursors[1] != "k9" {
		t.Fatal(ids, cursors)
	}
}

func TestUploadFileResumesAfterA409(t *testing.T) {
	var got strings.Builder
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/media/uploads":
			io.WriteString(w, `{"id":"u1","chunkBytes":4,"direct":false}`)
		case r.Method == "PATCH":
			b, _ := io.ReadAll(r.Body)
			if r.Header.Get("Upload-Offset") == "0" && got.Len() == 0 {
				got.Write(b[:2]) // the server kept only part of the first piece
				w.WriteHeader(409)
				io.WriteString(w, `{"offset":2}`)
				return
			}
			got.Write(b)
			io.WriteString(w, `{"offset":`+strconv.Itoa(got.Len())+`}`)
		case r.URL.Path == "/media/uploads/u1/complete":
			io.WriteString(w, `{"id":"m1"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	var last int64
	out, err := c.UploadFile(context.Background(), "a.mp4", strings.NewReader("abcdefghij"), 10, UploadOptions{
		OnProgress: func(_ string, sent, _ int64) { last = sent },
	})
	if err != nil || out["id"] != "m1" || got.String() != "abcdefghij" || last != 10 {
		t.Fatal(out, err, got.String(), last)
	}
}

func TestWaitUntilSettled(t *testing.T) {
	n := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if n++; n < 3 {
			io.WriteString(w, `{"id":"p1","status":"publishing"}`)
		} else {
			io.WriteString(w, `{"id":"p1","status":"partial"}`)
		}
	})
	p, err := c.WaitUntilSettled(context.Background(), "p1", WaitOptions{})
	if err != nil || p["status"] != "partial" || n != 3 {
		t.Fatal(p, err, n)
	}
}

func TestWaitForMediaWaitsOut404(t *testing.T) {
	n := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if n++; n < 2 {
			w.WriteHeader(404)
			io.WriteString(w, `{"code":"NOT_FOUND"}`)
			return
		}
		io.WriteString(w, `{"id":"m1"}`)
	})
	m, err := c.WaitForMedia(context.Background(), "m1", WaitOptions{})
	if err != nil || m["id"] != "m1" {
		t.Fatal(m, err)
	}
}

func TestImportURL(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/api/v1/media/import" || !strings.Contains(string(b), `"url":"https://x.test/a.png"`) {
			t.Errorf("%s %s", r.URL, b)
		}
		io.WriteString(w, `{"id":"m1"}`)
	})
	if _, err := c.ImportURL(context.Background(), "https://x.test/a.png", nil); err != nil {
		t.Fatal(err)
	}
}

func TestMatchChannels(t *testing.T) {
	chs := []NamedChannel{
		{ID: "c1", Name: "Crossly", Provider: "instagram", Handle: "crosslycommerce"},
		{ID: "c2", Name: "Crossly", Provider: "tiktok"},
		{ID: "c3", Name: "Partners", Provider: "discord-broadcast", Broadcast: true},
	}
	sets := []NamedSet{{Name: "Launch", ChannelIDs: []string{"c2"}}}
	for word, want := range map[string]string{"@crosslycommerce": "c1", "tiktok": "c2", "launch": "c2", "all": "c1,c2", "all+broadcast": "c1,c2,c3", "partners": "c3"} {
		got, err := MatchChannels(word, chs, sets)
		if err != nil || strings.Join(got, ",") != want {
			t.Fatal(word, got, err)
		}
	}
	if _, err := MatchChannels("crossly", chs, sets); err == nil || !strings.Contains(err.Error(), "matches 2") {
		t.Fatal(err)
	}
	if _, err := MatchChannels("x", chs, sets); err == nil || !strings.Contains(err.Error(), "No channel") {
		t.Fatal(err)
	}
}

func TestResolveChannels(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/sets" {
			io.WriteString(w, `[{"id":"s","name":"S","channelIds":["c1"]}]`)
			return
		}
		if r.URL.Query().Get("status") != "active" {
			t.Error(r.URL)
		}
		io.WriteString(w, `[{"id":"c1","name":"A","provider":"x","handle":null}]`)
	})
	ids, err := c.ResolveChannels(context.Background(), []string{"x", "s"})
	if err != nil || strings.Join(ids, ",") != "c1" {
		t.Fatal(ids, err)
	}
}
