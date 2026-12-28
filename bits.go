package bambu

import "strconv"

// The bits of the packed fields of a report, numbered from the lowest. A field
// of several bits is named after its lowest one.
const (
	// cfg
	cfgUpgradeRequired      = 2
	cfgRecording            = 3
	cfgHighResolution       = 4
	cfgFirstLayerInspection = 12
	cfgMonitoringLevel      = 13 // 2 bits
	cfgMonitoring           = 15
	cfgAutoRecovery         = 16
	cfgFilamentBackup       = 18
	cfgDoorCheck            = 20 // 2 bits
	cfgPromptSound          = 22
	cfgTangleDetection      = 23
	cfgBlobDetection        = 24
	cfgIdleHeating          = 32 // 2 bits
	cfgPurifyAir            = 36 // 2 bits
	cfgExtruderAirPrinting  = 41
	cfgBlobChoice           = 43 // 2 bits

	// fun
	funPromptSound     = 8
	funTangleDetection = 9
	funMotorNoise      = 10
	funDoor            = 12
	funBlobDetection   = 13
	funTimelapses      = 28
	funUnsignedRefused = 29 // set while Developer Mode is off
	funFileService     = 31
	funBedTempCommand  = 39 // set_bed_temp
	funSpaghetti       = 42
	funPurgePileup     = 43
	funNozzleClump     = 44
	funAirPrinting     = 45
	funAirDuctFilter   = 46
	funSkipObjects     = 49
	funNozzleRack      = 60
	funIdleHeating     = 62

	// fun2
	fun2InternalPrinting    = 0
	fun2BuildPlateAlignment = 2
	fun2PurifyAir           = 4
	fun2RemoteDrying        = 5
	fun2ForeignObject       = 13
	fun2Displacement        = 14
	fun2BlobChoice          = 15
	fun2InternalModels      = 17
	fun2MultiColorSlots     = 23
	fun2DoorSlowDown        = 27
	fun2ExtruderAirPrinting = 32

	// aux
	auxStorage  = 12 // 2 bits
	auxSwitcher = 29 // DevFilaSwitch.cpp

	// stat
	statRecording = 7
	statDoorOpen  = 23

	// home_flag
	homeAutoRecovery      = 4
	homeStorage           = 8 // 2 bits
	homeFilamentBackup    = 10
	homePromptSound       = 17
	homeHasPromptSound    = 18
	homeHasTangle         = 19
	homeTangleDetection   = 20
	homeMotorNoise        = 21
	homeDoorOpen          = 23
	homeBlobDetection     = 24
	homeHasBlobDetection  = 25
	homeAMSAirPrinting    = 28
	homeHasAMSAirPrinting = 29

	// flag3
	flag3EditWhilePrinting = 3
	flag3SignatureRequired = 4 // on the printers that send no fun
	flag3AMSProtocol       = 9

	// xcam.cfg; the two bits above a detector's switch hold its sensitivity
	xcfgSpaghetti           = 7
	xcfgPurgePileup         = 10
	xcfgNozzleClump         = 13
	xcfgAirPrinting         = 16
	xcfgBuildPlateAlignment = 20
	xcfgForeignObject       = 21
	xcfgDisplacement        = 22

	// parts of a report
	amsStatusState     = 8  // ams_status, 8 bits
	jobAttrResume      = 4  // job_attr, 4 bits
	extruderActive     = 4  // device.extruder.state, 4 bits
	extruderChanging   = 19 // device.extruder.state
	amsInfoExtruder    = 8  // ams.info, 4 bits; its type is the lowest 4
	amsInfoSwitchInput = 24 // ams.info, 4 bits
	dryingInfoState    = 4  // ams.info, 4 bits
	dryingInfoPhase    = 22 // ams.info, 2 bits
	dryerModuleState   = 2  // the dryer of a P3C, 4 bits
	dryerModulePhase   = 7  // 2 bits
	holderDirect       = 1  // device.holder.info2, 4 bits
	holderCalibrated   = 5  // device.holder.info2, a bit per position
	rackReading        = 4  // device.nozzle.state, 4 bits
	nozzleIDPlace      = 4  // device.nozzle.info.id: 1 is in the rack
	hotendUncertain    = 0  // device.nozzle.info.stat
	hotendCondition    = 1  // device.nozzle.info.stat, 2 bits
	airDuctPartFan     = 4  // the fan above a part's 4 bits of type
)

// packed is the bit fields of a status. A field that is absent or unreadable is
// zero and not OK.
type packed struct {
	// cfg, fun, fun2, aux and stat are hexadecimal text in the report, home is
	// home_flag and xcfg is xcam.cfg.
	cfg, fun, fun2, aux, stat uint64
	home, flag3, xcfg         uint64

	cfgOK, funOK, auxOK     bool
	homeOK, flag3OK, xcfgOK bool

	// full reports a printer that sends the newer fields, which Bambu Studio
	// only trusts when cfg, fun, aux and stat are all there.
	full bool
}

// trusted returns b without the newer fields when not all of them are there.
func (b packed) trusted() packed {
	if !b.full {
		b.cfg, b.fun, b.fun2, b.stat, b.cfgOK = 0, 0, 0, 0, false
	}

	return b
}

func unpackBits(p object) packed {
	b := packed{full: true}

	for _, key := range []string{"cfg", "fun", "aux", "stat"} {
		if _, ok := p[key]; !ok {
			b.full = false
		}
	}

	b.cfg, b.cfgOK = hexBits(p["cfg"])
	b.fun, b.funOK = hexBits(p["fun"])
	b.fun2, _ = hexBits(p["fun2"])
	b.aux, b.auxOK = hexBits(p["aux"])
	b.stat, _ = hexBits(p["stat"])

	// The printer may print these two as signed numbers.
	if flag, ok := number(p["home_flag"]); ok && flag >= -(1<<31) && flag <= 1<<32-1 {
		b.home, b.homeOK = uint64(int64(flag)), true
	}

	if flag, ok := number(p["flag3"]); ok {
		b.flag3, b.flag3OK = uint64(int64(flag)), true
	}

	if x, ok := number(obj(p["xcam"])["cfg"]); ok && x >= 0 {
		b.xcfg, b.xcfgOK = uint64(x), true
	}

	return b
}

// hexBits parses a hexadecimal bit field, keeping its low 64 bits.
func hexBits(v any) (uint64, bool) {
	s := str(v)
	if len(s) > 16 {
		s = s[len(s)-16:]
	}

	n, err := strconv.ParseUint(s, 16, 64)

	return n, err == nil
}

func set(v uint64, n int) bool { return v>>n&1 != 0 }
