package bambu_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/files"
)

// printer describes the printer the examples talk to.
func printer() *bambu.Printer {
	return &bambu.Printer{
		Host:       "192.168.1.50",
		Serial:     "22E8AJ000000001",
		AccessCode: bambu.NewAccessCode(os.Getenv("BAMBU_ACCESS_CODE")),
	}
}

// Connect and read what the printer is doing.
func ExampleDial() {
	client, err := bambu.Dial(context.Background(), printer())

	switch {
	case errors.Is(err, bambu.ErrAccessCode):
		log.Fatal("the access code on the printer's screen has changed")
	case errors.Is(err, bambu.ErrUnreachable):
		log.Fatal("is the printer on?")
	case err != nil:
		log.Fatal(err)
	}

	defer func() { _ = client.Close() }()

	status := client.Status()
	fmt.Println(client.Model().Name, status.State, status.Progress)
}

// Wait until the running job ends. The printer reports changes by itself, so
// there is nothing to poll.
func ExampleClient_Changed() {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()

	client, err := bambu.Dial(ctx, printer())
	if err != nil {
		log.Fatal(err)
	}

	defer func() { _ = client.Close() }()

	for {
		// Taken before Status, so that no report is missed.
		changed := client.Changed()

		status := client.Status()
		if !status.State.Busy() {
			fmt.Println("ended:", status.State)

			return
		}

		select {
		case <-changed:
		case <-client.Done():
			log.Print("connection lost")

			return
		case <-ctx.Done():
			log.Print(ctx.Err())

			return
		}
	}
}

// Send a file that was sliced for the printer and print its first plate with the
// filament in the second tray of the first AMS.
func ExampleClient_StartPrint() {
	ctx := context.Background()

	local, err := os.Open("benchy.gcode.3mf")
	if err != nil {
		log.Fatal(err)
	}

	defer func() { _ = local.Close() }()

	info, err := local.Stat()
	if err != nil {
		log.Print(err)

		return
	}

	storage, err := files.Dial(ctx, printer())
	if err != nil {
		log.Print(err)

		return
	}

	defer func() { _ = storage.Close() }()

	file, err := storage.Upload(ctx, "/benchy.gcode.3mf", local, info.Size())
	if err != nil {
		log.Print(err)

		return
	}

	client, err := bambu.Dial(ctx, printer())
	if err != nil {
		log.Print(err)

		return
	}

	defer func() { _ = client.Close() }()

	err = client.StartPrint(ctx, bambu.PrintJob{
		File:        file,
		Plate:       1,
		Filaments:   []bambu.Slot{bambu.NewSlot(0, 1)},
		BedLeveling: bambu.ChoiceAuto, // for a model that reports AutoCalibrates
	})

	var failed *bambu.CommandError

	switch {
	case errors.Is(err, bambu.ErrNoReply):
		// The print may have started: look before trying again.
		log.Print("no reply: ", client.Status().State)
	case errors.As(err, &failed):
		log.Print("the printer refused: ", failed)
	case err != nil:
		log.Print(err)
	}
}
