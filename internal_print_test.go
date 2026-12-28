package bambu_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

const (
	internalName = "benchy v2-1a2b3c.gcode.3mf"
	internalMD5  = "0e35d529087906d1882688e5fe8f2d9e"
)

// internalJob is a print of a file that was uploaded into the internal storage.
func internalJob(name, sum string) bambu.PrintJob {
	j := job()
	j.File, j.Timelapse = bambu.InternalPrintFile(name, sum), bambu.TimelapseInternal

	return j
}

func TestStartPrint_InternalStorage(t *testing.T) {
	t.Parallel()

	c, f := connected(t, bambutest.P2SStatus())

	if err := c.StartPrint(t.Context(), internalJob(internalName, internalMD5)); err != nil {
		t.Fatal(err)
	}

	got := lastBody(t, f)

	for key, want := range map[string]any{
		"url": "brtc://emmc/" + internalName, "file": internalName, "subtask_name": "benchy v2-1a2b3c",
		"md5": strings.ToUpper(internalMD5), "cfg": "4", "timelapse": true, "param": "Metadata/plate_2.gcode",
	} {
		if got[key] != want {
			t.Errorf("%s = %#v, want %#v", key, got[key], want)
		}
	}
}

func TestStartPrint_InternalStorageRefused(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		status map[string]any
		job    bambu.PrintJob
		want   error
	}{
		"not reported": {bambutest.DefaultStatus(), internalJob(internalName, internalMD5), bambu.ErrUnsupported},
		"a directory":  {bambutest.P2SStatus(), internalJob("a/b.gcode.3mf", internalMD5), bambu.ErrInvalidArgument},
		"no MD5":       {bambutest.P2SStatus(), internalJob(internalName, ""), bambu.ErrInvalidArgument},
	} {
		c, f := connected(t, tt.status)

		if err := c.StartPrint(t.Context(), tt.job); !errors.Is(err, tt.want) || len(controls(f)) != 0 {
			t.Errorf("%s: err = %v, want %v; sent %+v", name, err, tt.want, controls(f))
		}
	}
}
