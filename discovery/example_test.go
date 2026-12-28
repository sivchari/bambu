package discovery_test

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/sivchari/bambu/discovery"
)

// Find the printers on the local network.
func ExampleFind() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	found, err := discovery.Find(ctx)
	if err != nil {
		log.Fatal(err)
	}

	for _, a := range found {
		fmt.Println(a.Name, a.Serial, a.Host)
	}
}
