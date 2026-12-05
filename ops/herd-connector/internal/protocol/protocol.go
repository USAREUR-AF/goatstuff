// SPDX-License-Identifier: Apache-2.0

// Package protocol is wire protocol v1 between the herd console and the gear
// connector: JSON text frames over one WebSocket the connector dials. Every
// session is a channel on that one connection, keyed by sessionId.
//
// Console to connector: open, data, close.
// Connector to console: hello (first frame on a connection), data, close, error.
//
// The message shapes are herd's (Apache 2.0); this package adds the checks a
// frame must pass before the connector acts on it.
package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"unicode/utf8"
)

// Version is the wire version carried in hello.
const Version = 1

// Limits on what a frame may carry.
const (
	MaxSessionIDLen = 128
	MaxUsernameLen  = 64
	MaxModeLen      = 32
	MaxActorLen     = 256
	MaxReasonLen    = 1024
	MaxHostLen      = 253
	// MaxDataBytes bounds the decoded payload of one data frame.
	MaxDataBytes = 1 << 20
	// MaxFrameBytes bounds one frame on the wire: a full data frame in base64
	// plus its JSON envelope.
	MaxFrameBytes = MaxDataBytes/3*4 + 4096
)

// Error codes the connector sends.
const (
	CodeUnreachable     = "unreachable"
	CodeAuthFailed      = "auth_failed"
	CodeHostKeyMismatch = "hostkey_mismatch"
	CodeRefused         = "refused"
	CodeInternal        = "internal"
)

// ModeSSH is the one mode this connector carries: an interactive shell.
const ModeSSH = "ssh"

// Hello is the connector's first frame on a connection.
type Hello struct {
	Type          string `json:"type"`
	Version       int    `json:"version"`
	SpiffeID      string `json:"spiffeId"`
	Site          string `json:"site"`
	VersionString string `json:"version_string,omitempty"`
}

// Open asks the connector to open a session to one device.
type Open struct {
	Type      string  `json:"type"`
	SessionID string  `json:"sessionId"`
	Host      string  `json:"host"`
	Port      int     `json:"port"`
	Username  string  `json:"username"`
	Mode      string  `json:"mode"`
	Actor     *string `json:"actor"`
}

// Data carries session bytes, base64 in b64.
type Data struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionId"`
	B64       string `json:"b64"`
}

// Close ends a session.
type Close struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionId"`
	Reason    string `json:"reason,omitempty"`
}

// Error tells the console a session failed.
type Error struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionId"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

// NewData builds a data frame for p.
func NewData(sessionID string, p []byte) Data {
	return Data{Type: "data", SessionID: sessionID, B64: base64.StdEncoding.EncodeToString(p)}
}

// NewClose builds a close frame.
func NewClose(sessionID, reason string) Close {
	return Close{Type: "close", SessionID: sessionID, Reason: reason}
}

// NewError builds an error frame.
func NewError(sessionID, code, message string) Error {
	return Error{Type: "error", SessionID: sessionID, Code: code, Message: message}
}

// Frame is one validated frame. Exactly one of Open, Data, Close, Hello or
// Error is set; Payload is Data's decoded bytes.
type Frame struct {
	Type    string
	Open    *Open
	Data    *Data
	Payload []byte
	Close   *Close
	Hello   *Hello
	Error   *Error
}

// SessionID is the frame's session, or "" for hello.
func (f Frame) SessionID() string {
	switch {
	case f.Open != nil:
		return f.Open.SessionID
	case f.Data != nil:
		return f.Data.SessionID
	case f.Close != nil:
		return f.Close.SessionID
	case f.Error != nil:
		return f.Error.SessionID
	}
	return ""
}

// FrameError is a frame that failed validation. SessionID is set when the
// frame named a valid session id, so the caller can end that session alone.
type FrameError struct {
	SessionID string
	Reason    string
}

func (e *FrameError) Error() string {
	if e.SessionID == "" {
		return "bad frame: " + e.Reason
	}
	return fmt.Sprintf("bad frame for session %s: %s", e.SessionID, e.Reason)
}

// ParseConsole validates a frame from the console: open, data or close.
func ParseConsole(raw []byte) (Frame, error) {
	return parse(raw, map[string]bool{"open": true, "data": true, "close": true})
}

// ParseConnector validates a frame from a connector: hello, data, close or
// error. The stand-in console uses it.
func ParseConnector(raw []byte) (Frame, error) {
	return parse(raw, map[string]bool{"hello": true, "data": true, "close": true, "error": true})
}

type fields map[string]json.RawMessage

func parse(raw []byte, allowed map[string]bool) (Frame, error) {
	if len(raw) > MaxFrameBytes {
		return Frame{}, &FrameError{Reason: fmt.Sprintf("frame is %d bytes, more than %d", len(raw), MaxFrameBytes)}
	}
	var m fields
	if err := json.Unmarshal(raw, &m); err != nil {
		return Frame{}, &FrameError{Reason: "not a JSON object"}
	}
	typ, err := m.str("type", true)
	if err != nil {
		return Frame{}, &FrameError{Reason: err.Error()}
	}
	if !allowed[typ] {
		return Frame{}, &FrameError{Reason: fmt.Sprintf("type %q is not one this side accepts", truncate(typ, 32))}
	}

	var sid string
	if typ != "hello" {
		s, err := m.str("sessionId", true)
		if err != nil {
			return Frame{}, &FrameError{Reason: err.Error()}
		}
		if err := checkSessionID(s); err != nil {
			return Frame{}, &FrameError{Reason: err.Error()}
		}
		sid = s
	}
	bad := func(err error) (Frame, error) {
		return Frame{}, &FrameError{SessionID: sid, Reason: err.Error()}
	}

	f := Frame{Type: typ}
	switch typ {
	case "open":
		o := Open{Type: typ, SessionID: sid}
		if o.Host, err = m.str("host", true); err != nil {
			return bad(err)
		}
		if err := checkHost(o.Host); err != nil {
			return bad(err)
		}
		if o.Port, err = m.port("port"); err != nil {
			return bad(err)
		}
		if o.Username, err = m.str("username", true); err != nil {
			return bad(err)
		}
		if err := checkToken("username", o.Username, MaxUsernameLen); err != nil {
			return bad(err)
		}
		if o.Mode, err = m.str("mode", true); err != nil {
			return bad(err)
		}
		if err := checkToken("mode", o.Mode, MaxModeLen); err != nil {
			return bad(err)
		}
		if o.Actor, err = m.optStr("actor", MaxActorLen); err != nil {
			return bad(err)
		}
		f.Open = &o
	case "data":
		d := Data{Type: typ, SessionID: sid}
		if d.B64, err = m.str("b64", false); err != nil {
			return bad(err)
		}
		p, err := base64.StdEncoding.DecodeString(d.B64)
		if err != nil {
			return bad(fmt.Errorf("b64 is not standard base64"))
		}
		if len(p) > MaxDataBytes {
			return bad(fmt.Errorf("b64 decodes to %d bytes, more than %d", len(p), MaxDataBytes))
		}
		f.Data, f.Payload = &d, p
	case "close":
		c := Close{Type: typ, SessionID: sid}
		r, err := m.optStr("reason", MaxReasonLen)
		if err != nil {
			return bad(err)
		}
		if r != nil {
			c.Reason = *r
		}
		f.Close = &c
	case "error":
		e := Error{Type: typ, SessionID: sid}
		if e.Code, err = m.str("code", true); err != nil {
			return bad(err)
		}
		if e.Message, err = m.str("message", false); err != nil {
			return bad(err)
		}
		f.Error = &e
	case "hello":
		h := Hello{Type: typ}
		if err := json.Unmarshal(m["version"], &h.Version); err != nil || m["version"] == nil {
			return bad(fmt.Errorf("version is not an integer"))
		}
		if h.SpiffeID, err = m.str("spiffeId", true); err != nil {
			return bad(err)
		}
		if h.Site, err = m.str("site", true); err != nil {
			return bad(err)
		}
		if vs, err := m.optStr("version_string", MaxReasonLen); err != nil {
			return bad(err)
		} else if vs != nil {
			h.VersionString = *vs
		}
		f.Hello = &h
	}
	return f, nil
}

// str reads a required string field; nonEmpty refuses "".
func (m fields) str(name string, nonEmpty bool) (string, error) {
	raw, ok := m[name]
	if !ok {
		return "", fmt.Errorf("%s is missing", name)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("%s is not a string", name)
	}
	if nonEmpty && s == "" {
		return "", fmt.Errorf("%s is empty", name)
	}
	return s, nil
}

// optStr reads a string field that may be absent or null.
func (m fields) optStr(name string, max int) (*string, error) {
	raw, ok := m[name]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("%s is not a string or null", name)
	}
	if len(s) > max {
		return nil, fmt.Errorf("%s is longer than %d bytes", name, max)
	}
	if !utf8.ValidString(s) || hasControl(s) {
		return nil, fmt.Errorf("%s has a control character", name)
	}
	return &s, nil
}

func (m fields) port(name string) (int, error) {
	raw, ok := m[name]
	if !ok {
		return 0, fmt.Errorf("%s is missing", name)
	}
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] < '0' || t[0] > '9' {
		return 0, fmt.Errorf("%s is not a number", name)
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&n); err != nil {
		return 0, fmt.Errorf("%s is not a number", name)
	}
	v, err := n.Int64()
	if err != nil {
		return 0, fmt.Errorf("%s is not an integer", name)
	}
	if v < 1 || v > 65535 {
		return 0, fmt.Errorf("%s %d is outside 1 to 65535", name, v)
	}
	return int(v), nil
}

func checkSessionID(s string) error {
	if len(s) > MaxSessionIDLen {
		return fmt.Errorf("sessionId is longer than %d bytes", MaxSessionIDLen)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == ':'
		if !ok {
			return fmt.Errorf("sessionId has a character outside A-Z a-z 0-9 - _ . :")
		}
	}
	return nil
}

// checkHost accepts an IP address (no zone) or a DNS name.
func checkHost(h string) error {
	if a, err := netip.ParseAddr(h); err == nil {
		if a.Zone() != "" {
			return fmt.Errorf("host %q carries a zone", truncate(h, 64))
		}
		return nil
	}
	if len(h) > MaxHostLen {
		return fmt.Errorf("host is longer than %d bytes", MaxHostLen)
	}
	name := strings.TrimSuffix(h, ".")
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 {
			return fmt.Errorf("host %q is neither an address nor a DNS name", truncate(h, 64))
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
			if !ok || (c == '-' && (i == 0 || i == len(label)-1)) {
				return fmt.Errorf("host %q is neither an address nor a DNS name", truncate(h, 64))
			}
		}
	}
	return nil
}

// checkToken accepts printable text with no whitespace, up to max bytes.
func checkToken(name, s string, max int) error {
	if len(s) > max {
		return fmt.Errorf("%s is longer than %d bytes", name, max)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("%s is not UTF-8", name)
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("%s has whitespace or a control character", name)
		}
	}
	return nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < ' ' && r != '\t' || r == 0x7f {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
