package upgrade

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

// The sources of libraries are untrusted, and a small file can keep Go's parser
// or type checker busy forever or make it take all memory. So a second process
// of this program reads them, within these limits.
var (
	maxTime          = time.Minute // for the whole report
	maxMemory uint64 = 3 << 30
)

// ReaderCommand is the hidden command of that process, see Read.
const ReaderCommand = "_read-library"

const (
	exitMemory = 9        // the reader ended because of maxMemory
	maxAnswer  = 64 << 20 // for the process that asks, which has no limit
)

// ask lets a reader answer. If that fails, the report has what the index knows.
func (q *question) ask() *Report {
	ctx, cancel := context.WithTimeout(context.Background(), maxTime)
	defer cancel()
	r, err := q.read(ctx)
	if err == nil {
		return r
	}
	why := "reading the sources failed"
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		why = fmt.Sprintf("reading the sources took more than %v", maxTime)
	case errors.As(err, &exit) && exit.ExitCode() == exitMemory:
		why = fmt.Sprintf("reading the sources took more than %d MiB of memory", maxMemory>>20)
	}
	return q.answer(why)
}

func (q *question) read(ctx context.Context) (*Report, error) {
	program, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, program, ReaderCommand)
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	in, err := cmd.StdinPipe() // stays open: its end tells the reader to end too
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	encoder := gob.NewEncoder(in)
	sent := errors.Join(encoder.Encode(maxMemory), encoder.Encode(q))
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	r := &Report{}
	return r, errors.Join(sent, json.Unmarshal(out.Bytes(), r))
}

// Read is the reader: it takes a question from in and writes the report to out.
// It ends when in does, and so with the process that asks.
func Read(in io.Reader, out io.Writer) error {
	decoder := gob.NewDecoder(in)
	var memory uint64
	var q question
	if err := errors.Join(decoder.Decode(&memory), decoder.Decode(&q)); err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(io.Discard, in)
		os.Exit(1)
	}()
	debug.SetMaxStack(int(memory / 8))
	debug.SetMemoryLimit(int64(memory / 4 * 3)) // collect garbage in time
	go limitMemory(memory)
	answer, err := json.Marshal(q.answer(""))
	if err == nil && len(answer) > maxAnswer {
		err = errors.New("the answer is too long")
	}
	if err == nil {
		_, err = out.Write(answer)
	}
	return err
}

// limitMemory ends this process when it takes more memory than max. It asks Go's
// runtime, because not every system can limit a process: macOS has no way.
func limitMemory(max uint64) {
	taken := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	for ; ; time.Sleep(5 * time.Millisecond) {
		metrics.Read(taken)
		if taken[0].Value.Uint64()-taken[1].Value.Uint64() > max {
			os.Exit(exitMemory)
		}
	}
}
