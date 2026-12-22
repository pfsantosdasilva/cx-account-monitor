package rules

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDefault(t *testing.T) {
	got, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	want := []Rule{
		{ID: "error-rate", Type: ErrorRate, Threshold: 0.10, WindowMinutes: 5, MinEvents: 20, Severity: High},
		{ID: "latency-p95", Type: LatencyP95, Threshold: 2000, WindowMinutes: 5, MinEvents: 20, Severity: Medium},
		{ID: "inactivity", Type: Inactivity, Threshold: 15, MinEvents: 20, Severity: Medium},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Default() = %+v, want %+v", got, want)
	}
	if w := MaxWindow(got); w != 5*time.Minute {
		t.Errorf("MaxWindow = %s", w)
	}
}

func TestMaxWindow(t *testing.T) {
	if w := MaxWindow(nil); w != 0 {
		t.Errorf("MaxWindow(nil) = %s", w)
	}
	rules := []Rule{{WindowMinutes: 3}, {WindowMinutes: 30}, {Type: Inactivity, Threshold: 90}}
	if w := MaxWindow(rules); w != 30*time.Minute {
		t.Errorf("MaxWindow = %s", w)
	}
}

const valid = `{"id":"a","type":"error_rate","threshold":0.5,"window_minutes":5,"min_events":1,"severity":"low"}`

func doc(rules ...string) string { return `{"rules":[` + strings.Join(rules, ",") + `]}` }

func TestParseValidBounds(t *testing.T) {
	var twenty []string
	for i := range maxRules {
		twenty = append(twenty, strings.Replace(valid, `"a"`, `"r`+strings.Repeat("x", i)+`"`, 1))
	}
	tests := map[string]string{
		"max rules":        doc(twenty...),
		"trailing newline": doc(valid) + "\n",
		"max window":       doc(strings.Replace(valid, `"window_minutes":5`, `"window_minutes":60`, 1)),
		"max id":           doc(strings.Replace(valid, `"a"`, `"`+strings.Repeat("a", 40)+`"`, 1)),
		"latency":          doc(`{"id":"l","type":"latency_p95","threshold":9999,"window_minutes":1,"min_events":1,"severity":"critical"}`),
		"inactivity":       doc(`{"id":"i","type":"inactivity","threshold":10080,"min_events":1,"severity":"medium"}`),
	}
	for name, in := range tests {
		if _, err := Parse([]byte(in)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestParseInvalid(t *testing.T) {
	with := func(old, repl string) string { return doc(strings.Replace(valid, old, repl, 1)) }
	latency := func(v string) string {
		return doc(`{"id":"l","type":"latency_p95","threshold":` + v + `,"window_minutes":5,"min_events":1,"severity":"low"}`)
	}
	silence := func(fields string) string {
		return doc(`{"id":"i","type":"inactivity","min_events":1,"severity":"low",` + fields + `}`)
	}
	many := slices.Repeat([]string{valid}, maxRules+1)
	tests := map[string]struct{ in, want string }{
		"empty input":        {"", "parsing rules"},
		"not json":           {"rules", "parsing rules"},
		"null":               {"null", "got 0"},
		"no rules":           {doc(), "got 0"},
		"too many":           {doc(many...), "got 21"},
		"unknown top field":  {`{"rules":[],"x":1}`, "unknown field"},
		"unknown rule field": {with(`"id"`, `"x":1,"id"`), "unknown field"},
		"trailing document":  {doc(valid) + "{}", "after the document"},
		"trailing garbage":   {doc(valid) + "]", "after the document"},
		"wrong json type":    {with(`0.5`, `"0.5"`), "parsing rules"},
		"duplicate id":       {doc(valid, valid), "duplicate id"},
		"empty id":           {with(`"a"`, `""`), "id must match"},
		"uppercase id":       {with(`"a"`, `"A"`), "id must match"},
		"leading hyphen":     {with(`"a"`, `"-a"`), "id must match"},
		"hash in id":         {with(`"a"`, `"a#b"`), "id must match"},
		"long id":            {with(`"a"`, `"`+strings.Repeat("a", 41)+`"`), "id must match"},
		"unknown type":       {with(`error_rate`, `cpu`), "type must be"},
		"rate zero":          {with(`0.5`, `0`), "fraction"},
		"rate one":           {with(`0.5`, `1`), "fraction"},
		"rate percent":       {with(`0.5`, `10`), "fraction"},
		"rate missing":       {with(`"threshold":0.5,`, ``), "fraction"},
		"latency zero":       {latency("0"), "below 10000"},
		"latency at limit":   {latency("10000"), "below 10000"},
		"silence zero":       {silence(`"threshold":0`), "whole minutes"},
		"silence fraction":   {silence(`"threshold":1.5`), "whole minutes"},
		"silence too long":   {silence(`"threshold":10081`), "whole minutes"},
		"silence window":     {silence(`"threshold":15,"window_minutes":5`), "does not apply"},
		"silence window 0":   {silence(`"threshold":15,"window_minutes":0`), "does not apply"},
		"window missing":     {with(`"window_minutes":5,`, ``), "window_minutes must be"},
		"window zero":        {with(`"window_minutes":5`, `"window_minutes":0`), "window_minutes must be"},
		"window too long":    {with(`"window_minutes":5`, `"window_minutes":61`), "window_minutes must be"},
		"min events zero":    {with(`"min_events":1`, `"min_events":0`), "min_events"},
		"min events missing": {with(`"min_events":1,`, ``), "min_events"},
		"bad severity":       {with(`"low"`, `"urgent"`), "severity must be"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := Parse([]byte(tt.in))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
			if got != nil {
				t.Errorf("rules = %+v, want none", got)
			}
		})
	}
}

func TestParseReportsAllErrors(t *testing.T) {
	_, err := Parse([]byte(doc(
		strings.Replace(valid, `0.5`, `2`, 1),
		`{"id":"second","type":"inactivity","threshold":5,"min_events":0,"severity":"no"}`)))
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{`rule 1 ("a"): threshold`, `rule 2 ("second"): min_events`, `rule 2 ("second"): severity`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
