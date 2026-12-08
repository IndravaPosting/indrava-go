// Package indrava is the Go client for the Indrava social media scheduling API.
//
// Every operation of the public API is a method on Client; Call runs one by its id and decodes
// into your own type. The package uses only the standard library.
//
//	client := indrava.NewClient("") // reads INDRAVA_API_KEY
//	channels, err := client.ChannelsList(ctx, nil)
package indrava

//go:generate go run ./internal/gen
