package indrava

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// UploadOptions configures UploadFile. All fields are optional.
type UploadOptions struct {
	ClientID string
	// Resume is the upload id of an upload started earlier (OnProgress reports it).
	Resume     string
	OnProgress func(uploadID string, sent, size int64)
}

// UploadFile adds a file of any size through the resumable upload, piece by piece (straight to
// the storage where the server offers it), going on from where it stopped after a dropped
// connection. An *os.File is an io.ReaderAt; size is its length in bytes.
func (c *Client) UploadFile(ctx context.Context, name string, file io.ReaderAt, size int64, o UploadOptions) (map[string]any, error) {
	base := c.baseURL + "/media/uploads" // outside /api/v1, beside /media/upload
	id, offset, chunk, direct := o.Resume, int64(0), int64(16<<20), false
	if id != "" {
		var at struct{ Offset int64 }
		if _, err := c.send(ctx, http.MethodGet, base+"/"+id, http.Header{}, nil, &at); err != nil {
			return nil, err
		}
		offset = at.Offset
		// a piece is 16 MB on every server so far; direct is found out by asking for a part address
		_, err := c.send(ctx, http.MethodGet, base+"/"+id+"/part?offset="+strconv.FormatInt(offset, 10), http.Header{}, nil, nil)
		direct = err == nil
	} else {
		in := map[string]any{"name": name, "size": size}
		if o.ClientID != "" {
			in["clientId"] = o.ClientID
		}
		body, _ := json.Marshal(in)
		var made struct {
			ID         string
			ChunkBytes int64
			Direct     bool
		}
		if _, err := c.send(ctx, http.MethodPost, base, http.Header{"Content-Type": {"application/json"}}, body, &made); err != nil {
			return nil, err
		}
		id, direct = made.ID, made.Direct
		if made.ChunkBytes > 0 {
			chunk = made.ChunkBytes
		}
	}
	failures := 0
	for offset < size {
		piece := make([]byte, min(chunk, size-offset))
		if _, err := file.ReadAt(piece, offset); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		err := c.sendPiece(ctx, base+"/"+id, offset, piece, direct, &offset)
		if err != nil {
			var apiErr *Error
			if ctx.Err() != nil || (errors.As(err, &apiErr) && apiErr.Status < 500 && apiErr.Status != 429) {
				return nil, err
			}
			if failures++; failures > 5 {
				return nil, err
			}
			if err := c.sleep(ctx, time.Second<<failures); err != nil {
				return nil, err
			}
			// where the server is now: a piece that arrived before the line dropped is not sent again
			var at struct{ Offset int64 }
			if _, err := c.send(ctx, http.MethodGet, base+"/"+id, http.Header{}, nil, &at); err != nil {
				return nil, err
			}
			offset = at.Offset
		} else {
			failures = 0
		}
		if o.OnProgress != nil {
			o.OnProgress(id, offset, size)
		}
	}
	var out map[string]any
	_, err := c.send(ctx, http.MethodPost, base+"/"+id+"/complete", http.Header{}, nil, &out)
	return out, err
}

func (c *Client) sendPiece(ctx context.Context, target string, offset int64, piece []byte, direct bool, next *int64) error {
	if direct {
		var part struct{ URL string }
		if _, err := c.send(ctx, http.MethodGet, target+"/part?offset="+strconv.FormatInt(offset, 10), http.Header{}, nil, &part); err != nil {
			return err
		}
		// a presigned address: our bearer must not go to the store
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, part.URL, bytes.NewReader(piece))
		if err != nil {
			return err
		}
		req.ContentLength = int64(len(piece))
		res, err := c.http.Do(req)
		if err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode >= 300 {
			return &Error{Status: res.StatusCode, Message: "The storage refused a piece"}
		}
		*next = offset + int64(len(piece))
		return nil
	}
	h := http.Header{"Upload-Offset": {strconv.FormatInt(offset, 10)}, "Content-Type": {"application/offset+octet-stream"}}
	var at struct{ Offset *int64 }
	_, err := c.send(ctx, http.MethodPatch, target, h, piece, &at)
	var apiErr *Error
	// 409: the server has more or less than we thought; it says how much
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
		err = json.Unmarshal(apiErr.Body, &at)
	}
	if err != nil {
		return err
	}
	if at.Offset != nil {
		*next = *at.Offset
	}
	return nil
}

// ImportURL adds a file from a public address (POST /media/import). extra may be nil.
func (c *Client) ImportURL(ctx context.Context, address string, extra map[string]any) (map[string]any, error) {
	in := map[string]any{"url": address}
	for k, v := range extra {
		in[k] = v
	}
	var out map[string]any
	return out, c.Call(ctx, "media.importUrl", in, &out)
}

// WaitOptions: Timeout defaults to 10 minutes; the pause starts at Interval (2 s) and grows to 30 s.
type WaitOptions struct{ Timeout, Interval time.Duration }

// waitFor calls poll with a growing pause until it answers something, or the timeout passes.
func (c *Client) waitFor(ctx context.Context, what string, o WaitOptions, poll func() (map[string]any, error)) (map[string]any, error) {
	if o.Timeout == 0 {
		o.Timeout = 10 * time.Minute
	}
	if o.Interval == 0 {
		o.Interval = 2 * time.Second
	}
	until := time.Now().Add(o.Timeout)
	for wait := o.Interval; ; wait = min(wait*3/2, 30*time.Second) {
		found, err := poll()
		if err != nil || found != nil {
			return found, err
		}
		if time.Now().Add(wait).After(until) {
			return nil, fmt.Errorf("indrava: timed out waiting for %s", what)
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// WaitForMedia answers the file once the library has it: it waits while GET /media/{id} answers 404.
func (c *Client) WaitForMedia(ctx context.Context, id string, o WaitOptions) (map[string]any, error) {
	return c.waitFor(ctx, "media "+id, o, func() (map[string]any, error) {
		var m map[string]any
		err := c.Call(ctx, "media.get", map[string]any{"id": id}, &m)
		var apiErr *Error
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return nil, nil
		}
		return m, err
	})
}

// WaitUntilSettled answers the post once every channel is done: published, failed, partly
// published, or a draft again after its mediaAsync files failed. Its targets carry remoteUrl,
// error and errorCode. It returns an error when the timeout passes first.
func (c *Client) WaitUntilSettled(ctx context.Context, postID string, o WaitOptions) (map[string]any, error) {
	return c.waitFor(ctx, "post "+postID, o, func() (map[string]any, error) {
		var p map[string]any
		if err := c.Call(ctx, "posts.get", map[string]any{"id": postID}, &p); err != nil {
			return nil, err
		}
		status, _ := p["status"].(string)
		// a draft with a problem: its mediaAsync files could not be fetched
		if slices.Contains([]string{"published", "failed", "partial"}, status) || (status == "draft" && p["draftProblem"] != nil) {
			return p, nil
		}
		return nil, nil
	})
}

// NamedChannel is what MatchChannels reads of a channel.
type NamedChannel struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Handle   string `json:"handle"`
	// Broadcast marks a partner/broadcast channel: left out of "all", kept by "all+broadcast" or by name.
	Broadcast bool `json:"broadcast"`
}

// NamedSet is what MatchChannels reads of a channel set.
type NamedSet struct {
	Name       string   `json:"name"`
	ChannelIDs []string `json:"channelIds"`
}

func sameName(a, b string) bool {
	return a != "" && strings.EqualFold(strings.TrimPrefix(a, "@"), strings.TrimPrefix(b, "@"))
}

// MatchChannels answers the channel ids for one word as the CLI's --channel takes it: an id,
// "all" (every channel but partner/broadcast ones), "all+broadcast" (those too), a channel set's name (all its channels), or one channel by platform ("instagram"),
// "@handle" or name. A word that matches several channels (or none) is an error listing them.
func MatchChannels(word string, channels []NamedChannel, sets []NamedSet) ([]string, error) {
	ids := make([]string, len(channels))
	for i, c := range channels {
		ids[i] = c.ID
	}
	// a broadcast channel fans out to partners: only "all+broadcast" or its own name sends there
	if word == "all+broadcast" {
		return ids, nil
	}
	if word == "all" {
		out := []string{}
		for _, c := range channels {
			if !c.Broadcast {
				out = append(out, c.ID)
			}
		}
		return out, nil
	}
	if slices.Contains(ids, word) {
		return []string{word}, nil
	}
	for _, s := range sets {
		if sameName(s.Name, word) {
			return s.ChannelIDs, nil
		}
	}
	pick := func(ok func(NamedChannel) bool) (out []NamedChannel) {
		for _, c := range channels {
			if ok(c) {
				out = append(out, c)
			}
		}
		return out
	}
	var found []NamedChannel
	if strings.HasPrefix(word, "@") {
		found = pick(func(c NamedChannel) bool { return sameName(c.Handle, word) })
	} else if found = pick(func(c NamedChannel) bool { return c.Provider == word }); len(found) == 0 {
		found = pick(func(c NamedChannel) bool { return sameName(c.Name, word) || sameName(c.Handle, word) })
	}
	switch len(found) {
	case 1:
		return []string{found[0].ID}, nil
	case 0:
		return nil, fmt.Errorf("No channel matches %q", word)
	}
	listed := make([]string, len(found))
	for i, c := range found {
		listed[i] = fmt.Sprintf("%s (%s %s)", c.ID, c.Provider, c.Name)
	}
	return nil, fmt.Errorf("%q matches %d channels: %s", word, len(found), strings.Join(listed, ", "))
}

// ResolveChannels answers the channel ids for words as MatchChannels takes them, without duplicates.
// Only ids come back: when the words were anything but "all" alone, add "includeBroadcast": true to
// the post, or the API answers 400 broadcast_not_confirmed for a partner channel.
func (c *Client) ResolveChannels(ctx context.Context, words []string) ([]string, error) {
	var channels []NamedChannel
	if err := c.Call(ctx, "channels.list", map[string]any{"status": "active"}, &channels); err != nil {
		return nil, err
	}
	var sets []NamedSet
	if c.Call(ctx, "channelSets.list", nil, &sets) != nil {
		sets = nil
	}
	var out []string
	for _, w := range words {
		ids, err := MatchChannels(w, channels, sets)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out, nil
}
