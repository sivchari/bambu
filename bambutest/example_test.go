package bambutest_test

import (
	"context"
	"fmt"
	"log"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

func ExampleNewPrinter() {
	fake := bambutest.NewPrinter()
	defer fake.Close()

	ctx := context.Background()

	client, err := bambu.Dial(ctx, fake.Config())
	if err != nil {
		log.Fatal(err)
	}

	defer func() { _ = client.Close() }()

	if err := client.Pause(ctx); err != nil {
		log.Fatal(err)
	}

	commands := fake.Commands()
	fmt.Println(client.Model().Name, client.Status().State)
	fmt.Println(commands[len(commands)-1].Name())
	// Output:
	// P2S IDLE
	// pause
}
