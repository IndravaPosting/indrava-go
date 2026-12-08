// Lists every scheduled post, following the cursor. Needs INDRAVA_API_KEY.
package main

import (
	"context"
	"fmt"
	"log"

	indrava "github.com/IndravaPosting/indrava-go"
)

func main() {
	client := indrava.NewClient("")
	for post, err := range client.Pages(context.Background(), "posts.list", map[string]any{"status": []string{"scheduled"}}) {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(post["id"], post["scheduledAt"])
	}
}
