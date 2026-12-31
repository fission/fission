// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"os"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestParseOutputFormat(t *testing.T) {
	tests := []struct {
		in      string
		want    OutputFormat
		wantErr bool
	}{
		{"", OutputTable, false},
		{"wide", OutputWide, false},
		{"json", OutputJSON, false},
		{"yaml", OutputYAML, false},
		{"JSON", OutputJSON, false}, // case-insensitive
		{"name", "", true},
		{"xml", "", true},
	}
	for _, tt := range tests {
		got, err := ParseOutputFormat(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseOutputFormat(%q) err=%v, wantErr=%v", tt.in, err, tt.wantErr)
		}
		if err == nil && got != tt.want {
			t.Errorf("ParseOutputFormat(%q)=%q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestEncode(t *testing.T) {
	items := []map[string]string{{"name": "a"}, {"name": "b"}}

	j, err := encode(OutputJSON, items)
	if err != nil {
		t.Fatal(err)
	}
	var back []map[string]string
	if err := json.Unmarshal(j, &back); err != nil {
		t.Fatalf("json did not round-trip: %v\n%s", err, j)
	}
	if len(back) != 2 || back[0]["name"] != "a" {
		t.Fatalf("unexpected json: %s", j)
	}

	y, err := encode(OutputYAML, items)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(y), "name: a") {
		t.Fatalf("unexpected yaml: %s", y)
	}
}

func TestAgeOf(t *testing.T) {
	if got := AgeOf(metav1.Time{}); got != NoneValue {
		t.Errorf("zero time should render %q, got %q", NoneValue, got)
	}
	if got := AgeOf(metav1.Now()); got == NoneValue || got == "" {
		t.Errorf("recent time should render a duration, got %q", got)
	}
}

func TestConditionStatus(t *testing.T) {
	conds := []metav1.Condition{
		{Type: "Ready", Status: metav1.ConditionTrue},
		{Type: "BuildSucceeded", Status: metav1.ConditionFalse},
	}

	tests := []struct {
		name     string
		conds    []metav1.Condition
		condType string
		want     string
	}{
		{"true condition", conds, "Ready", "True"},
		{"false condition", conds, "BuildSucceeded", "False"},
		{"missing condition", conds, "Progressing", NoneValue},
		{"nil conditions", nil, "Ready", NoneValue},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ConditionStatus(tt.conds, tt.condType); got != tt.want {
				t.Errorf("ConditionStatus() = %q, want %q", got, tt.want)
			}
		})
	}
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns what it wrote.
func captureStdout(t *testing.T, fn func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	orig := os.Stdout
	t.Cleanup(func() { os.Stdout = orig })
	os.Stdout = w
	if err := fn(); err != nil {
		t.Fatalf("fn returned error: %v", err)
	}
	w.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestPrintItems(t *testing.T) {
	// PrintItems writes to os.Stdout; capture it to assert the row mapping is
	// applied to every item in order.
	type row struct {
		name, ready string
	}
	items := []row{{"a", "True"}, {"b", NoneValue}}

	out := captureStdout(t, func() error {
		PrintItems([]string{"NAME", "READY"}, items, func(it row) []string {
			return []string{it.name, it.ready}
		})
		return nil
	})
	for _, want := range []string{"NAME", "READY", "a", "True", "b", NoneValue} {
		if !strings.Contains(out, want) {
			t.Errorf("PrintItems output missing %q; got:\n%s", want, out)
		}
	}
}

func TestPrintObjectsTableAndWide(t *testing.T) {
	// Exported fields: encoding/json/v2 (unlike v1) refuses to marshal a
	// struct with no exported fields instead of emitting a useless {} — and
	// every production PrintObjects row type has exported fields.
	type row struct{ Name, Ready, Age string }
	items := []row{{"a", "True", "5m"}, {"b", NoneValue, "1h"}}
	hdr := []string{"NAME", "READY"}
	rowFn := func(r row) []string { return []string{r.Name, r.Ready} }
	wideHdr := []string{"AGE"}
	wideFn := func(r row) []string { return []string{r.Age} }

	out := captureStdout(t, func() error { return PrintObjects(OutputTable, items, hdr, rowFn, wideHdr, wideFn) })
	if strings.Contains(out, "AGE") {
		t.Errorf("table output must not include wide columns:\n%s", out)
	}
	if !strings.Contains(out, "NAME") || !strings.Contains(out, "a") {
		t.Errorf("table missing base columns:\n%s", out)
	}

	out = captureStdout(t, func() error { return PrintObjects(OutputWide, items, hdr, rowFn, wideHdr, wideFn) })
	if !strings.Contains(out, "AGE") || !strings.Contains(out, "5m") {
		t.Errorf("wide output missing AGE:\n%s", out)
	}

	out = captureStdout(t, func() error { return PrintObjects(OutputJSON, items, hdr, rowFn, wideHdr, wideFn) })
	if !strings.HasPrefix(strings.TrimSpace(out), "[") {
		t.Errorf("json output should be an array:\n%s", out)
	}
}

func TestPrintStructured(t *testing.T) {
	obj := map[string]string{"name": "hello"}

	out := captureStdout(t, func() error {
		handled, err := PrintStructured(OutputTable, obj)
		if handled {
			t.Error("table must not be handled by PrintStructured")
		}
		return err
	})
	if out != "" {
		t.Errorf("expected no output for table, got %q", out)
	}

	out = captureStdout(t, func() error {
		handled, err := PrintStructured(OutputYAML, obj)
		if !handled {
			t.Error("yaml must be handled")
		}
		return err
	})
	if !strings.Contains(out, "name: hello") {
		t.Errorf("yaml not printed:\n%s", out)
	}
}

func TestPrintConditionsTo(t *testing.T) {
	t.Run("empty is a no-op", func(t *testing.T) {
		var buf bytes.Buffer
		PrintConditionsTo(&buf, nil)
		if buf.Len() != 0 {
			t.Errorf("expected no output for empty conditions, got %q", buf.String())
		}
	})

	t.Run("renders rows", func(t *testing.T) {
		var buf bytes.Buffer
		PrintConditionsTo(&buf, []metav1.Condition{
			{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Available", Message: "backend serving", ObservedGeneration: 42},
		})
		out := buf.String()
		for _, want := range []string{"CONDITIONS:", "TYPE", "Ready", "True", "Available", "backend serving", "OBSERVEDGENERATION", "42"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q; got:\n%s", want, out)
			}
		}
	})
}

func TestPrintTableRowsAlign(t *testing.T) {
	// PrintTable writes to os.Stdout; here we exercise the same shaping the
	// list commands rely on (header + string rows) via NewTabWriter so the
	// formatting contract is covered without capturing global stdout.
	var buf bytes.Buffer
	w := NewTabWriter(&buf)
	headers := []string{"NAME", "READY"}
	rows := [][]string{{"hello", "True"}, {"world", NoneValue}}
	if _, err := w.Write([]byte(strings.Join(headers, "\t") + "\n")); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := w.Write([]byte(strings.Join(r, "\t") + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"NAME", "READY", "hello", "True", "world", NoneValue} {
		if !strings.Contains(out, want) {
			t.Errorf("table output missing %q; got:\n%s", want, out)
		}
	}
}

// TestEncodeJSONLenientAndDeterministic pins two contracts of the -o json
// encoder: it must render a record whose raw passthrough fields carry
// degenerate user bytes (duplicate keys) instead of failing the whole
// listing, and its map-key order must be stable across calls so diffs and
// golden-output scripts keep working (v1 sorted keys; v2 needs Deterministic).
func TestEncodeJSONLenientAndDeterministic(t *testing.T) {
	type withRaw struct {
		Name   string         `json:"name"`
		Schema jsontext.Value `json:"schema"`
	}
	v := withRaw{Name: "x", Schema: jsontext.Value(`{"a":1,"a":2}`)}
	out, err := encode(OutputJSON, v)
	if err != nil {
		t.Fatalf("encode must tolerate duplicate keys in raw fields: %v", err)
	}
	// WithIndent reformats the raw value, so assert both duplicate members
	// survived rather than exact bytes.
	if got := strings.Count(string(out), `"a"`); got != 2 {
		t.Fatalf("both duplicate members should pass through, found %d in %s", got, out)
	}

	m := map[string]string{"zeta": "1", "alpha": "2", "mid": "3", "beta": "4"}
	first, err := encode(OutputJSON, m)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		again, err := encode(OutputJSON, m)
		if err != nil {
			t.Fatal(err)
		}
		if string(again) != string(first) {
			t.Fatalf("map key order must be deterministic:\n%s\nvs\n%s", first, again)
		}
	}
}
