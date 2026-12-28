# bambu

[![Go Reference](https://pkg.go.dev/badge/github.com/sivchari/bambu.svg)](https://pkg.go.dev/github.com/sivchari/bambu)

A Go library for Bambu Lab 3D printers on the local network: status, control, files, camera and starting prints. It needs no Bambu cloud account.

> [!IMPORTANT]
> Unofficial, not affiliated with Bambu Lab. Only a P2S has been tried.

```bash
go get github.com/sivchari/bambu
```

```go
printer := &bambu.Printer{
	Host:       "192.168.1.50",
	Serial:     "22E8AJ000000001",
	AccessCode: bambu.NewAccessCode(os.Getenv("BAMBU_ACCESS_CODE")),
}

client, err := bambu.Dial(ctx, printer)
if err != nil {
	log.Fatal(err)
}
defer client.Close()

status := client.Status()
fmt.Println(client.Model().Name, status.State, status.Progress)
```

| Package | For |
|---|---|
| `bambu` | status, control and prints |
| `bambu/files` | the USB stick or SD card, and the internal storage |
| `bambu/camera` | a picture; needs `ffmpeg`, except on the A1, A1 mini, A2L, P1P and P1S |
| `bambu/discovery` | finding printers on the network |
| `bambu/bambutest` | a simulated printer for tests |

- **Control needs Developer Mode** on the printer, which disconnects it from the Bambu cloud and the Handy app.
- **The library cannot see whether the build plate is empty.** Look before starting a print or a calibration.
- **`ErrNoReply` means unknown, not failed.** Read the status before sending a command again.

## License

[MIT](LICENSE)
