// Lists the workspace's channels. Needs INDRAVA_API_KEY.
package main

import (
	"context"
	"fmt"
	"log"

	indrava "github.com/IndravaPosting/indrava-go"
)

func main() {
	client := indrava.NewClient("")
	var channels []map[string]any
	if err := client.Call(context.Background(), "channels.list", nil, &channels); err != nil {
		log.Fatal(err)
	}
	for _, c := range channels {
		fmt.Println(c["id"], c["provider"], c["name"])
	}
}
