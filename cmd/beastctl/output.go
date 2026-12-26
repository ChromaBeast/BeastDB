package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"os"
	"strconv"
	"unicode/utf8"
)

// jsonOutput holds the --json flag of the command being run.
var jsonOutput bool

func jsonFlag(fs *flag.FlagSet) {
	fs.BoolVar(&jsonOutput, "json", false, "Write JSON to stdout")
}

// The types below are the --json output. Scripts depend on the field names.
// Keys are strings because a 64-bit number is not safe in a JSON number.

type jsonRecord struct {
	Key string `json:"key"`
	// Exactly one is set: Value for valid UTF-8, ValueBase64 otherwise.
	Value       *string `json:"value,omitempty"`
	ValueBase64 *string `json:"value_base64,omitempty"`
}

type jsonStored struct {
	Key    string `json:"key"`
	Stored bool   `json:"stored"`
}

type jsonDeleted struct {
	Key     string `json:"key"`
	Deleted bool   `json:"deleted"`
}

type jsonPing struct {
	Address   string `json:"address"`
	Healthy   bool   `json:"healthy"`
	LatencyUS int64  `json:"latency_us"`
}

type jsonCollection struct {
	Name      string `json:"name"`
	Prefix    uint32 `json:"prefix"`
	CreatedAt int64  `json:"created_at"`
}

type jsonIndex struct {
	Name       string `json:"name"`
	Collection string `json:"collection"`
	Prefix     uint32 `json:"prefix"`
	Field      string `json:"field"`
	Type       string `json:"type"`
	State      string `json:"state"`
	Entries    uint64 `json:"entries"`
	Skipped    uint64 `json:"skipped"`
	Examined   uint64 `json:"examined"`
	CreatedAt  int64  `json:"created_at"`
}

func keyString(key uint64) string { return strconv.FormatUint(key, 10) }

func newJSONRecord(key uint64, value []byte) jsonRecord {
	r := jsonRecord{Key: keyString(key)}
	if utf8.Valid(value) {
		s := string(value)
		r.Value = &s
	} else {
		s := base64.StdEncoding.EncodeToString(value)
		r.ValueBase64 = &s
	}
	return r
}

// printJSON writes v to stdout as one line.
func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}
