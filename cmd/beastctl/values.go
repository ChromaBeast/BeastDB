package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/ChromaBeast/beastdb/internal/api"
)

// valueSource holds the three ways `put` can be given a value.
type valueSource struct {
	literal, file, b64 string
}

func valueFlags(fs *flag.FlagSet) *valueSource {
	s := &valueSource{}
	fs.StringVar(&s.literal, "value", "", "Record value (JSON or string)")
	fs.StringVar(&s.file, "value-file", "", "Read the value from this file ('-' for stdin)")
	fs.StringVar(&s.b64, "value-base64", "", "Record value, base64 encoded")
	return s
}

// read returns the value from whichever one flag was given. An explicitly empty
// value is a value, so presence is what counts, not content.
func (s *valueSource) read(fs *flag.FlagSet, stdin io.Reader) ([]byte, error) {
	given := 0
	for _, name := range []string{"value", "value-file", "value-base64"} {
		if flagSet(fs, name) {
			given++
		}
	}
	if given != 1 {
		return nil, errors.New("give exactly one of --value, --value-file or --value-base64")
	}

	switch {
	case flagSet(fs, "value"):
		return []byte(s.literal), nil
	case flagSet(fs, "value-base64"):
		v, err := base64.StdEncoding.DecodeString(s.b64)
		if err != nil {
			return nil, fmt.Errorf("--value-base64: %w", err)
		}
		return v, nil
	}

	in := stdin
	if s.file != "-" {
		f, err := os.Open(s.file)
		if err != nil {
			return nil, fmt.Errorf("--value-file: %w", err)
		}
		defer f.Close()
		in = f
	}
	// Stop one byte past the server's limit instead of buffering any amount.
	v, err := io.ReadAll(io.LimitReader(in, api.MaxValueSize+1))
	if err != nil {
		return nil, fmt.Errorf("--value-file: %w", err)
	}
	if len(v) > api.MaxValueSize {
		return nil, fmt.Errorf("--value-file: value exceeds the %d byte limit", api.MaxValueSize)
	}
	return v, nil
}
