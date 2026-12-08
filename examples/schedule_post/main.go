// Uploads a picture and schedules a post with it. Usage: schedule_post photo.jpg <channelId>
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	indrava "github.com/IndravaPosting/indrava-go"
)

func main() {
	ctx := context.Background()
	client := indrava.NewClient("")
	f, err := os.Open(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	media, err := client.Upload(ctx, "photo.jpg", f, "image/jpeg", "")
	if err != nil {
		log.Fatal(err)
	}
	post, err := client.PostsSave(ctx, indrava.PostsSaveInput{
		Action:      "schedule", // needs the posts:publish scope; "draft" does not
		ScheduledAt: indrava.Ptr("2027-01-31T09:00:00Z"),
		Parts:       []map[string]any{{"text": "Hello from the Go SDK", "mediaIds": []string{media["id"].(string)}}},
		Targets:     []map[string]any{{"channelId": os.Args[2]}},
	}, indrava.WithIdempotencyKey("go-example-1")) // a retry returns the same post
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(post)
}
