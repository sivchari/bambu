package files

import (
	"testing"
	"time"
)

// A name is taken exactly. An unreadable listing must not look like an empty
// directory, and no name may lead out of the directory that was listed.
func TestParseList(t *testing.T) {
	t.Parallel()

	const line = "-rw-r--r--    1 103      107          7 Feb 27 08:00 "

	if got, err := parseList("/", line+" leading space\r\n", time.Now()); err != nil || len(got) != 1 || got[0].Path != "/ leading space" {
		t.Errorf("got %+v, %v", got, err)
	}

	for _, listing := range []string{"01-02-26  03:04PM  12 a.3mf\r\n", line + "../../.profile\r\n"} {
		if got, err := parseList("/", listing, time.Now()); err == nil {
			t.Errorf("%q: accepted %+v", listing, got)
		}
	}
}
