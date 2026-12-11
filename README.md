# indrava-go

[![CI](https://github.com/IndravaPosting/indrava-go/actions/workflows/ci.yml/badge.svg)](https://github.com/IndravaPosting/indrava-go/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/IndravaPosting/indrava-go.svg)](https://pkg.go.dev/github.com/IndravaPosting/indrava-go)

The Go client for the [Indrava](https://indrava.net) API: schedule and publish social media posts,
manage channels, media, approvals, the inbox and analytics. One method per API operation (all
701), typed input structs, retries on 429, standard library only. Go 1.23 or newer.

## Install

```sh
go get github.com/IndravaPosting/indrava-go
```

## Quickstart

```go
package main

import (
	"context"
	"fmt"
	"log"

	indrava "github.com/IndravaPosting/indrava-go"
)

func main() {
	ctx := context.Background()
	client := indrava.NewClient("") // empty: reads INDRAVA_API_KEY

	var channels []struct{ ID, Name string }
	if err := client.Call(ctx, "channels.list", nil, &channels); err != nil {
		log.Fatal(err)
	}

	post, err := client.PostsSave(ctx, indrava.PostsSaveInput{
		Action:      "schedule",
		ScheduledAt: indrava.Ptr("2027-01-31T09:00:00Z"),
		Parts:       []map[string]any{{"text": "Hello from Indrava"}},
		Targets:     []map[string]any{{"channelId": channels[0].ID}},
	}, indrava.WithIdempotencyKey("launch-1")) // a retry returns the same post
	fmt.Println(post, err)
}
```

## Authentication

Make an API key in the app under Developers; its scopes decide what it may call (`InfoMe` says
which). Pass it to `NewClient` or set `INDRAVA_API_KEY`. `WithTokenFunc` supplies a token per
request, for OAuth tokens that rotate. Without the `posts:publish` scope a key only saves drafts.

## Usage

- `posts.save` is `client.PostsSave`, `analytics.overview` is `client.AnalyticsOverview`. Each takes
  an input struct (path, query and body fields in one; optional scalars are pointers, use `indrava.Ptr`)
  and returns the decoded JSON as `any`.
- For your own types use `client.Call(ctx, "posts.get", map[string]any{"id": id}, &post)`.
- Errors are `*indrava.Error` with `Status`, `Code`, `Message`, `Data`, `Body` and, on a 429,
  `RetryAfter` (`errors.As`). A 429 is retried twice by default (`WithMaxRetries`), waiting for `Retry-After`.
- `client.Pages(ctx, "posts.list", ...)` is an iterator over every item, following the cursor (the `X-Next-Cursor` header).
- `client.Upload(ctx, "photo.jpg", reader, "image/jpeg", "")` adds a file to the media library; pass
  the answer's `id` in a part's `mediaIds`.
- `client.UploadFile(ctx, name, file, size, indrava.UploadOptions{})` sends a file of any size through
  the resumable upload (`Resume`, `OnProgress`); `client.ImportURL` adds one from a public address and
  `client.WaitForMedia` waits until the library has it.
- `client.WaitUntilSettled(ctx, postID, indrava.WaitOptions{})` polls a post until it is published,
  failed, `partial`, or a draft again after its `mediaAsync` files failed.
- A 403 `INSUFFICIENT_SCOPE` names the missing scope in `Data["required"]`.
- Another host: `WithBaseURL("https://api.example.com")` (origin, without `/api/v1`) or `INDRAVA_BASE_URL`.

## Channel words

`client.ResolveChannels(ctx, words)` (and `MatchChannels` for one word) turns the words the CLI's `--channel` takes into channel ids: an id,
`all` (every channel but partner/broadcast ones), `all+broadcast` (those too), a channel set's name,
a platform, an `@handle` or a channel name. A word that matches several channels, or none, is an error
listing them.

It answers only ids. When the words were anything but `all` alone, add `"includeBroadcast": true` to the post you
create, dry-run or validate with them: the API answers 400 `broadcast_not_confirmed` to a key that
sends partner broadcast channels by id without it.

## Webhooks

```go
body, _ := io.ReadAll(r.Body) // the raw body, not re-encoded JSON
ev, err := indrava.ParseWebhook(secret, body, r.Header) // checks the signature and its age
if err != nil {
	http.Error(w, "bad signature", 400)
	return
}
if ev.Type == indrava.EventPostPublished {
	d, _ := ev.Decode() // *indrava.PostPublishedData
	fmt.Println(d.(*indrava.PostPublishedData).PostID)
}
```

`VerifyWebhook(secret, body, r.Header)` only checks the signature. Every event type is an `Event…`
constant with a typed `…Data` struct.

`examples/` has listing channels, scheduling a post with media and listing posts.

## Development

`operations_gen.go` is generated from `openapi.json`: `go generate ./...` (`go run ./internal/gen -check`
fails when stale). Tests: `go test ./...`.

## Links

[API docs](https://indrava.forumulate.com) · [App](https://app.indrava.net) · MCP server: `https://api.indrava.net/mcp`
 · other SDKs: [indrava-python](https://github.com/IndravaPosting/indrava-python), [indrava-ruby](https://github.com/IndravaPosting/indrava-ruby)

MIT licensed.
