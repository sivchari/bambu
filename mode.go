package bambu

import (
	"fmt"
	"strings"
)

// Mode is what a printer is set up to do, for printers with laser and cutting
// modules. It is empty when the report does not say.
type Mode string

// Modes.
const (
	ModeFDM   Mode = "3d_printing"
	ModeLaser Mode = "laser"
	ModeCut   Mode = "cutting"
	ModeOther Mode = "other"
)

// Module is a laser or cutting module mounted on the toolhead. It is empty when
// the printer reports none.
type Module string

// Modules.
const (
	ModuleLaser  Module = "laser"
	ModuleCutter Module = "cutter"
)

// The bits of print.device.type (DevInfo.h).
const (
	modeBitFDM   = 0x001
	modeBitLaser = 0x010
	modeBitCut   = 0x100
)

func parseMode(s *snapshot, p object, m Model) {
	device := obj(p["device"])
	s.printsInCutMode = modelTraits(m).printsInCutMode

	if bits, ok := number(device["type"]); ok {
		switch mode := int(bits); {
		case mode&modeBitFDM != 0:
			s.Mode = ModeFDM
		case mode&modeBitLaser != 0:
			s.Mode = ModeLaser
		case mode&modeBitCut != 0:
			s.Mode = ModeCut
		default:
			s.Mode = ModeOther
		}
	}

	tool := obj(device["ext_tool"])
	if integer(tool["mount"]) != 1 && integer(tool["mount_3d"]) != 1 {
		return
	}

	switch kind := str(tool["type"]); {
	case strings.HasPrefix(kind, "LB"):
		s.Module = ModuleLaser
	case strings.HasPrefix(kind, "CP"):
		s.Module = ModuleCutter
	}
}

// errMode refuses what Bambu Studio does not do while the printer says it is set
// up for something other than 3D printing: it neither prints, calibrates, heats
// nor changes filament then. It has no error for 3D printing or an unsaid mode.
var errMode = map[Mode]error{
	ModeLaser: fmt.Errorf("%w: the printer is in laser mode; set it up for 3D printing on the printer first", ErrState),
	ModeCut:   fmt.Errorf("%w: the printer is in cutting mode; set it up for 3D printing on the printer first", ErrState),
	ModeOther: fmt.Errorf("%w: the printer is in a mode that is not 3D printing; "+
		"set it up for 3D printing on the printer first", ErrState),
}
