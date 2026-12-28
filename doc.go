// Package bambu talks to Bambu Lab printers on the local network. No cloud is
// used.
//
// A [Printer] describes one printer: its address, serial number and LAN access
// code. [Dial] connects to it for status and control. Its subpackages do the
// rest: files reads and writes the USB stick or SD card and the storage built
// into the printer, camera takes pictures, discovery finds printers that
// announce themselves, and bambutest is a fake printer for tests.
//
// # Connections
//
// Status and control use MQTT over TLS on port 8883, files implicit FTPS on
// port 990. A1, A2L and P1 printers serve camera pictures on port 6000; the
// others serve video over RTSPS on port 322, which takes the ffmpeg program to
// decode. On some of those, port 6000 serves the internal storage.
// [Printer.DialContext] replaces how all of them are opened.
//
// # Control
//
// A [Client] pauses, resumes and stops jobs, sets temperatures, fans, speed and
// light, loads and skips, and starts prints. It also changes the printer's
// settings, dries the spools in an AMS, says what a slot holds, answers the
// error that stopped a job, runs calibrations and chooses flow dynamics
// profiles. [Client.Status] tells which of these a printer offers, in
// [Status.Settings], [Status.Calibrations], [AMS.CanDry],
// [Status.CanSkipObjects] and [Status.StoresFlowProfiles]; what a printer does
// not report is refused.
//
// A printer with a nozzle rack prints only from a [RackPlan], which
// [Client.PlanRackPrint] makes after checking that every filament gets the
// hotend it was sliced for.
//
// Such a print, and one from the AMS lite of an A2L, has to be asked for with
// [PrintJob.AllowUntried]: no real printer is known to have carried one out.
//
// # Developer Mode
//
// A printer accepts commands from this package only while Developer Mode is on.
// It is switched on at the printer, under LAN Only mode, and doing so
// disconnects the printer from the Bambu cloud. Status, files and camera work
// without it. A command refused for this fails with [ErrDeveloperModeOff].
//
// A command whose reply does not arrive fails with [ErrNoReply]: the printer may
// or may not have carried it out, so do not repeat it without looking. So does
// an upload or a removal of a file whose request was sent and never answered.
//
// What the printer's state does not allow, such as changing filament during a
// job or heating while the printer does not say what it is doing, fails with
// [ErrState] without being sent, so a caller's own checks are a second layer.
// [Client.DryRun] gets such a refusal ahead of time, for a caller that has a
// person confirm before it sends.
//
// There is deliberately no method that sends arbitrary G-code: every command
// this package sends is built from checked values.
//
// # Certificates
//
// A printer's certificate is issued by a Bambu Lab authority and names the
// serial number, not an address. Every TLS connection verifies the chain against
// the Bambu Lab authorities bundled with this package, or [Printer.RootCAs], and
// compares the name with the serial number. The access code is sent only after
// that check. Skipping it takes [Printer.InsecureSkipVerify].
//
// Not every port sends the intermediate authority that issued the certificate:
// port 6000 of a P2S sends the certificate alone. It is then taken from the MQTT
// port of the same printer by a handshake that sends nothing else, and serves
// only as a link to a trusted authority.
//
// # Models
//
// [ModelOf] knows what each printer model can do. A printer of an unknown
// model can only be read.
package bambu
