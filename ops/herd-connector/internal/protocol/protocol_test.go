// SPDX-License-Identifier: Apache-2.0

package protocol

import (
	"errors"
	"strings"
	"testing"
)

func TestParseConsoleAccepts(t *testing.T) {
	cases := map[string]string{
		"open by address":  `{"type":"open","sessionId":"s-1","host":"192.0.2.7","port":22,"username":"admin","mode":"ssh","actor":"user@example.org"}`,
		"open by name":     `{"type":"open","sessionId":"a.b:c_d","host":"sw1.zagros.example.org","port":2222,"username":"netops","mode":"ssh","actor":null}`,
		"open IPv6":        `{"type":"open","sessionId":"s","host":"2001:db8::1","port":22,"username":"u","mode":"cli"}`,
		"data":             `{"type":"data","sessionId":"s","b64":"aGVsbG8K"}`,
		"empty data":       `{"type":"data","sessionId":"s","b64":""}`,
		"close":            `{"type":"close","sessionId":"s"}`,
		"close, reason":    `{"type":"close","sessionId":"s","reason":"operator left"}`,
		"unknown field ok": `{"type":"close","sessionId":"s","extra":1}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			f, err := ParseConsole([]byte(raw))
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if f.SessionID() == "" {
				t.Fatal("no session id")
			}
		})
	}
	f, _ := ParseConsole([]byte(`{"type":"data","sessionId":"s","b64":"aGVsbG8K"}`))
	if string(f.Payload) != "hello\n" {
		t.Fatalf("payload %q", f.Payload)
	}
}

func TestParseConsoleRefuses(t *testing.T) {
	long := strings.Repeat("a", MaxSessionIDLen+1)
	cases := []struct {
		name, raw, sid, says string
	}{
		{"not JSON", `{"type":`, "", "not a JSON object"},
		{"array", `[1]`, "", "not a JSON object"},
		{"no type", `{"sessionId":"s"}`, "", "type is missing"},
		{"type not a string", `{"type":1,"sessionId":"s"}`, "", "type is not a string"},
		{"connector type from console", `{"type":"hello","version":1,"spiffeId":"x","site":"y"}`, "", "not one this side accepts"},
		{"unknown type", `{"type":"exec","sessionId":"s"}`, "", "not one this side accepts"},
		{"no session", `{"type":"close"}`, "", "sessionId is missing"},
		{"empty session", `{"type":"close","sessionId":""}`, "", "sessionId is empty"},
		{"session not a string", `{"type":"close","sessionId":7}`, "", "sessionId is not a string"},
		{"session too long", `{"type":"close","sessionId":"` + long + `"}`, "", "longer than 128"},
		{"session bad char", `{"type":"close","sessionId":"a b"}`, "", "character outside"},
		{"port zero", `{"type":"open","sessionId":"s","host":"192.0.2.1","port":0,"username":"u","mode":"ssh"}`, "s", "outside 1 to 65535"},
		{"port high", `{"type":"open","sessionId":"s","host":"192.0.2.1","port":65536,"username":"u","mode":"ssh"}`, "s", "outside 1 to 65535"},
		{"port fraction", `{"type":"open","sessionId":"s","host":"192.0.2.1","port":22.5,"username":"u","mode":"ssh"}`, "s", "not an integer"},
		{"port string", `{"type":"open","sessionId":"s","host":"192.0.2.1","port":"22","username":"u","mode":"ssh"}`, "s", "not a number"},
		{"port missing", `{"type":"open","sessionId":"s","host":"192.0.2.1","username":"u","mode":"ssh"}`, "s", "port is missing"},
		{"host missing", `{"type":"open","sessionId":"s","port":22,"username":"u","mode":"ssh"}`, "s", "host is missing"},
		{"host with port", `{"type":"open","sessionId":"s","host":"192.0.2.1:22","port":22,"username":"u","mode":"ssh"}`, "s", "neither an address"},
		{"host with slash", `{"type":"open","sessionId":"s","host":"a/b","port":22,"username":"u","mode":"ssh"}`, "s", "neither an address"},
		{"host option", `{"type":"open","sessionId":"s","host":"-oProxyCommand=x","port":22,"username":"u","mode":"ssh"}`, "s", "neither an address"},
		{"host zone", `{"type":"open","sessionId":"s","host":"fe80::1%eth0","port":22,"username":"u","mode":"ssh"}`, "s", "zone"},
		{"username empty", `{"type":"open","sessionId":"s","host":"192.0.2.1","port":22,"username":"","mode":"ssh"}`, "s", "username is empty"},
		{"username space", `{"type":"open","sessionId":"s","host":"192.0.2.1","port":22,"username":"a b","mode":"ssh"}`, "s", "whitespace"},
		{"mode missing", `{"type":"open","sessionId":"s","host":"192.0.2.1","port":22,"username":"u"}`, "s", "mode is missing"},
		{"actor number", `{"type":"open","sessionId":"s","host":"192.0.2.1","port":22,"username":"u","mode":"ssh","actor":3}`, "s", "actor is not a string"},
		{"bad base64", `{"type":"data","sessionId":"s","b64":"%%%"}`, "s", "not standard base64"},
		{"b64 missing", `{"type":"data","sessionId":"s"}`, "s", "b64 is missing"},
		{"reason number", `{"type":"close","sessionId":"s","reason":5}`, "s", "reason is not a string"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseConsole([]byte(c.raw))
			var fe *FrameError
			if !errors.As(err, &fe) {
				t.Fatalf("accepted, or not a FrameError: %v", err)
			}
			if fe.SessionID != c.sid {
				t.Fatalf("session %q, want %q", fe.SessionID, c.sid)
			}
			if !strings.Contains(fe.Reason, c.says) {
				t.Fatalf("reason %q does not say %q", fe.Reason, c.says)
			}
		})
	}
}

func TestParseConsoleRefusesOversize(t *testing.T) {
	big := strings.Repeat("A", MaxFrameBytes)
	if _, err := ParseConsole([]byte(`{"type":"data","sessionId":"s","b64":"` + big + `"}`)); err == nil {
		t.Fatal("accepted a frame over MaxFrameBytes")
	}
}

func TestParseConnector(t *testing.T) {
	f, err := ParseConnector([]byte(`{"type":"hello","version":1,"spiffeId":"spiffe://zagros.example.org/herd/connector","site":"zagros","version_string":"0.1.0"}`))
	if err != nil || f.Hello == nil || f.Hello.Site != "zagros" || f.Hello.Version != 1 {
		t.Fatalf("hello: %+v %v", f.Hello, err)
	}
	f, err = ParseConnector([]byte(`{"type":"error","sessionId":"s","code":"refused","message":"mode not supported"}`))
	if err != nil || f.Error.Code != CodeRefused {
		t.Fatalf("error: %+v %v", f.Error, err)
	}
	if _, err := ParseConnector([]byte(`{"type":"open","sessionId":"s","host":"192.0.2.1","port":22,"username":"u","mode":"ssh"}`)); err == nil {
		t.Fatal("a connector frame parser accepted open")
	}
	if _, err := ParseConnector([]byte(`{"type":"hello","spiffeId":"x","site":"y"}`)); err == nil {
		t.Fatal("hello with no version accepted")
	}
}
