package camera_test

import (
	"context"
	"log"
	"os"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/camera"
)

// Take a picture. A P2S needs ffmpeg for this.
func ExampleSnapshot() {
	printer := &bambu.Printer{
		Host:       "192.168.1.50",
		Serial:     "22E8AJ000000001",
		AccessCode: bambu.NewAccessCode(os.Getenv("BAMBU_ACCESS_CODE")),
	}

	jpeg, err := camera.Snapshot(context.Background(), printer)
	if err != nil {
		log.Fatal(err)
	}

	if err := os.WriteFile("printer.jpg", jpeg, 0o600); err != nil {
		log.Fatal(err)
	}
}
