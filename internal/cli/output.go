package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/model"
)

// Variables so that tests can capture them.
var (
	out    io.Writer = os.Stdout
	errOut io.Writer = os.Stderr
)

func renderResult(r *model.Result) error {
	if flagNDJSON {
		printCompact(r)
		return nil
	}
	printPretty(r)
	return nil
}

// printPretty turns HTML escaping off, because log text is full of <, > and &.
func printPretty(v any) {
	fmt.Fprintln(out, string(marshal(v, true)))
}

func printCompact(v any) {
	fmt.Fprintln(out, string(marshal(v, false)))
}

func marshal(v any, indent bool) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if indent {
		e.SetIndent("", "  ")
	}
	_ = e.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}

// renderError writes to stderr, so a caller that pipes stdout to jq is unaffected.
func renderError(ce *core.Error) {
	type errBody struct {
		Code    int    `json:"code"`
		Msg     string `json:"message"`
		Details any    `json:"details,omitempty"`
	}
	env := struct {
		Error errBody `json:"error"`
	}{Error: errBody{Code: int(ce.Code), Msg: ce.Msg, Details: ce.Details}}
	fmt.Fprintln(errOut, string(marshal(env, true)))
}
