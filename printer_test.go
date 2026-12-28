package bambu_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sivchari/bambu"
)

const secretCode = "87654321"

func TestAccessCode_NeverPrinted(t *testing.T) {
	t.Parallel()

	s := bambu.NewAccessCode(secretCode)
	p := bambu.Printer{Host: "192.0.2.1", Serial: "22E8AJ000000001", AccessCode: s}

	type exported struct{ Code bambu.AccessCode }

	type unexported struct {
		code    bambu.AccessCode
		printer bambu.Printer
	}

	outputs := []string{s.String()}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		outputs = append(outputs,
			fmt.Sprintf(verb, s),
			fmt.Sprintf(verb, &s),
			fmt.Sprintf(verb, exported{Code: s}),
			fmt.Sprintf(verb, unexported{code: s}),
			fmt.Sprintf(verb, p),
			fmt.Sprintf(verb, &p),
			fmt.Sprintf(verb, unexported{printer: p}),
		)
	}

	js, err := json.Marshal(exported{Code: s})
	if err != nil {
		t.Fatal(err)
	}

	var logged bytes.Buffer

	slog.New(slog.NewJSONHandler(&logged, nil)).Info("x", "code", s, "printer", exported{Code: s}, "p", p)
	slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "code", s, "printer", unexported{code: s}, "p", &p)

	outputs = append(outputs, string(js), logged.String())

	for _, out := range outputs {
		for _, leak := range []string{secretCode, fmt.Sprintf("%x", secretCode)} {
			if strings.Contains(out, leak) {
				t.Errorf("secret leaked: %s", out)
			}
		}
	}

	if string(js) != `{"Code":"[redacted]"}` {
		t.Errorf("JSON = %s", js)
	}

	if s.Reveal() != secretCode {
		t.Errorf("Reveal() = %q", s.Reveal())
	}
}
