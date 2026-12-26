package client

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
)

// hashID returns the top 56 bits of SHA-256(id).
func hashID(id string) uint64 {
	sum := sha256.Sum256([]byte(id))
	return binary.BigEndian.Uint64(sum[:8]) >> 8
}

// encodeEnvelope wraps value with its ID: {"id":...,"value":<json>} when value
// is JSON, otherwise {"id":...,"data":"<base64>"}. The JSON is spliced in
// unchanged; json.Marshal would compact and re-escape it.
func encodeEnvelope(id string, value []byte) []byte {
	var head bytes.Buffer
	head.WriteString(`{"id":`)
	enc := json.NewEncoder(&head)
	enc.SetEscapeHTML(false) // keep the stored ID readable by index filters
	_ = enc.Encode(id)       // encoding a string cannot fail
	head.Truncate(head.Len() - 1)
	prefix := head.Bytes()
	prefix = prefix[:len(prefix):len(prefix)]

	if trimmed := bytes.Trim(value, " \t\r\n"); json.Valid(trimmed) {
		env := append(append(append(prefix, `,"value":`...), trimmed...), '}')
		if json.Valid(env) { // the wrapper can exceed the decoder's nesting limit
			return env
		}
	}
	env := append(prefix, `,"data":"`...)
	env = base64.StdEncoding.AppendEncode(env, value)
	return append(env, `"}`...)
}

// decodeEnvelope reverses encodeEnvelope.
func decodeEnvelope(raw []byte) (id string, value []byte, ok bool) {
	fields, ok := uniqueFields(raw)
	if !ok || len(fields) != 2 {
		return "", nil, false
	}
	var idp *string
	if json.Unmarshal(fields["id"], &idp) != nil || idp == nil {
		return "", nil, false
	}
	if v, found := fields["value"]; found {
		return *idp, v, true
	}
	var data *string
	if json.Unmarshal(fields["data"], &data) != nil || data == nil {
		return "", nil, false
	}
	b, err := base64.StdEncoding.DecodeString(*data)
	return *idp, b, err == nil
}

// uniqueFields splits a JSON object into its members. It refuses a repeated
// name: a map would keep the last value while index filters read the first.
func uniqueFields(raw []byte) (map[string]json.RawMessage, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		name, isName := t.(string)
		if _, seen := fields[name]; err != nil || !isName || seen {
			return nil, false
		}
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			return nil, false
		}
		fields[name] = v
	}
	return fields, true
}
