package bambu

// Storage tells whether the printer can use its USB stick or SD card.
type Storage int

// Storage values. Unknown is not the same as none. The others are in the order
// of the two bits the printer reports them in.
const (
	StorageUnknown Storage = iota
	StorageNone
	StorageNormal
	StorageAbnormal
	StorageReadOnly
)

// String returns "none", "normal", "abnormal", "read-only" or "unknown".
func (s Storage) String() string {
	switch s {
	case StorageNone:
		return "none"
	case StorageNormal:
		return "normal"
	case StorageAbnormal:
		return "abnormal"
	case StorageReadOnly:
		return "read-only"
	case StorageUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

// storage decodes the storage state with Bambu Studio's precedence: bits 12-13
// of aux when the printer reports cfg, fun, aux and stat, else bits 8-9 of
// home_flag, else the sdcard flag. A field that is there but unreadable makes
// the state unknown.
func storage(p object, b packed) Storage {
	if p["cfg"] != nil && p["fun"] != nil && p["aux"] != nil && p["stat"] != nil && p["aux"] != "" {
		if !b.auxOK {
			return StorageUnknown
		}

		return StorageNone + Storage(b.aux>>auxStorage&3)
	}

	if _, reported := p["home_flag"]; reported {
		if !b.homeOK {
			return StorageUnknown
		}

		return StorageNone + Storage(b.home>>homeStorage&3)
	}

	switch p["sdcard"] {
	case true:
		return StorageNormal
	case false:
		return StorageNone
	default:
		return StorageUnknown
	}
}

// InternalStorage is what a printer reports about the storage built into it, as
// [Status.InternalStorage]. The zero value gives no access to it.
type InternalStorage struct {
	// FileService reports the file service on port 6000.
	FileService bool
	// Timelapses reports that timelapse videos can be kept there.
	Timelapses bool
	// Models reports that the model files there can be listed and read.
	Models bool
	// Printing reports that the printer can print from there.
	Printing bool
}

// Kinds returns the lists that can be read, none without the file service.
func (s InternalStorage) Kinds() []FileKind {
	var kinds []FileKind

	if s.FileService && s.Timelapses {
		kinds = append(kinds, FileTimelapse)
	}

	if s.FileService && s.Models {
		kinds = append(kinds, FileModel)
	}

	return kinds
}

// internalStorage decodes the capability bits Bambu Studio reads for the
// internal storage.
func internalStorage(b packed) InternalStorage {
	return InternalStorage{
		FileService: set(b.fun, funFileService),
		Timelapses:  set(b.fun, funTimelapses),
		Models:      set(b.fun2, fun2InternalModels),
		Printing:    set(b.fun2, fun2InternalPrinting),
	}
}

// FileKind names one of the file lists of the internal storage.
type FileKind string

// The lists of the internal storage.
const (
	FileTimelapse FileKind = "timelapse"
	FileModel     FileKind = "model"
)

// Space is the room for files in one place, in kilobytes.
type Space struct {
	FreeKB  int64
	TotalKB int64
}

// TimelapseSpace is the room for timelapse videos; nil means not reported.
type TimelapseSpace struct {
	Internal *Space
	External *Space
}

func timelapseSpace(cam object) *TimelapseSpace {
	read := func(kind string) *Space {
		free, freeOK := number(cam["tl_"+kind+"_free_kb"])
		total, totalOK := number(cam["tl_"+kind+"_total_kb"])

		if !freeOK || !totalOK || free < 0 || total <= 0 {
			return nil
		}

		return &Space{FreeKB: int64(free), TotalKB: int64(total)}
	}

	out := TimelapseSpace{Internal: read("internal"), External: read("external")}
	if out == (TimelapseSpace{}) {
		return nil
	}

	return &out
}
