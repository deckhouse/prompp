package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alecthomas/kingpin/v2"

	"github.com/prometheus/prometheus/pp/go/storage/catalog"
)

const (
	// headLogFileName is the name of the head catalog file in the working dir.
	headLogFileName = "head.log"
	// headLogTimeLayout is the UTC layout of the timestamps in the output.
	headLogTimeLayout = "2006-01-02 15:04:05.000"
	// headLogMinYear and headLogMaxYear bound the timestamps that are printed as a date.
	headLogMinYear = 1
	headLogMaxYear = 9999
)

type cmdHeadLog struct {
	path        string
	raw         bool
	total       bool
	withDeleted bool
}

func registerCmdHeadLog(cmd *cmdHeadLog, clause *kingpin.CmdClause) {
	clause.Arg("path", "Path to the head catalog file. Default: head.log in the working dir.").
		StringVar(&cmd.path)

	clause.Flag("raw", "Print each record of the file before the heads. "+
		"Records of the log file version 3 are deltas: only the present fields are printed.").
		Short('r').BoolVar(&cmd.raw)

	clause.Flag("total", "Print the number of heads (and of corrupted heads) by status.").
		Short('t').BoolVar(&cmd.total)

	clause.Flag("deleted", "Print deleted heads also. "+
		"Compaction removes deleted heads, so only heads deleted after the last compaction are known.").
		Short('d').BoolVar(&cmd.withDeleted)
}

// Do reads the head catalog read-only and prints the heads to out. It prints the readable heads also
// when the file is damaged, and then returns the error.
func (cmd *cmdHeadLog) Do(out io.Writer, workingDir string) error {
	path := cmd.path
	if path == "" {
		path = filepath.Join(workingDir, headLogFileName)
	}

	contents, readErr := catalog.ReadLogFile(path)
	if err := cmd.print(out, contents); err != nil {
		return err
	}

	if readErr != nil {
		return fmt.Errorf("read %s: %w", path, readErr)
	}

	return nil
}

// statusCounter counts the heads and the corrupted heads of one status.
type statusCounter struct {
	status    string
	total     int
	corrupted int
}

func (cmd *cmdHeadLog) print(out io.Writer, contents *catalog.LogContents) error {
	var b strings.Builder
	if cmd.raw {
		for i := range contents.Records {
			writeRawRecord(&b, i, &contents.Records[i], contents.Version)
		}
	}

	var counters []statusCounter
	for i := range contents.Heads {
		head := &contents.Heads[i]
		if !cmd.withDeleted && isDeleted(head) {
			continue
		}

		status, corrupted := headStatus(head), deref(head.Corrupted)
		fmt.Fprintf(&b, "%s %s %s %s\n", head.ID, formatTimestamp(deref(head.CreatedAt)), status, corruptedName(corrupted))
		counters = countStatus(counters, status, corrupted)
	}

	// A file without a readable version has no heads to count.
	if cmd.total && contents.Version != 0 {
		b.WriteString("Total: ")
		for i, c := range counters {
			if i > 0 {
				b.WriteString(", ")
			}

			fmt.Fprintf(&b, "%s(%d", c.status, c.total)
			if c.corrupted > 0 {
				fmt.Fprintf(&b, "/%d", c.corrupted)
			}

			b.WriteString(")")
		}

		b.WriteString("\n")
	}

	_, err := io.WriteString(out, b.String())

	return err
}

// writeRawRecord prints a record. The records of the log file versions 1 and 2 are full snapshots with
// the last appended segment id; the records of the version 3 are deltas with the segments count.
func writeRawRecord(b *strings.Builder, index int, r *catalog.LogRecord, version uint64) {
	fmt.Fprintf(b, "Record #%d:\n", index)
	fmt.Fprintf(b, "  id: %s\n", r.ID)
	writeRawField(b, "numberOfShards", r.NumberOfShards, func(v uint16) string { return strconv.Itoa(int(v)) })
	writeRawField(b, "createdAt", r.CreatedAt, formatTimestamp)
	writeRawField(b, "updatedAt", r.UpdatedAt, formatTimestamp)
	writeRawField(b, "deletedAt", r.DeletedAt, formatTimestamp)
	writeRawField(b, "corrupted", r.Corrupted, formatBool)
	writeRawField(b, "status", r.Status, catalog.Status.String)
	if version < catalog.LogFileVersionV3 {
		fmt.Fprintf(b, "  lastAppendedSegmentID: %s\n", lastAppendedSegmentID(deref(r.NumberOfSegments)))
	} else {
		writeRawField(b, "numberOfSegments", r.NumberOfSegments, func(v uint32) string { return strconv.Itoa(int(v)) })
		writeRawField(b, "mint", r.Mint, formatTimestamp)
		writeRawField(b, "maxt", r.Maxt, formatTimestamp)
	}

	b.WriteString("\n")
}

// writeRawField prints a field if it is present in the record.
func writeRawField[T any](b *strings.Builder, name string, value *T, format func(T) string) {
	if value != nil {
		fmt.Fprintf(b, "  %s: %s\n", name, format(*value))
	}
}

// countStatus adds a head to the counter of its status, the counters keep the order of the first status.
func countStatus(counters []statusCounter, status string, corrupted bool) []statusCounter {
	i := 0
	for i < len(counters) && counters[i].status != status {
		i++
	}

	if i == len(counters) {
		counters = append(counters, statusCounter{status: status})
	}

	counters[i].total++
	if corrupted {
		counters[i].corrupted++
	}

	return counters
}

// deref returns the value, or the zero value for an absent field.
func deref[T any](value *T) T {
	if value == nil {
		var zero T
		return zero
	}

	return *value
}

// formatBool formats a bool in the style of the raw output.
func formatBool(v bool) string {
	if v {
		return "True"
	}

	return "False"
}

// corruptedName returns the name of the corruption state of a head.
func corruptedName(corrupted bool) string {
	if corrupted {
		return "corrupted"
	}

	return "ok"
}

// formatTimestamp formats a timestamp in milliseconds as a UTC date, 0 as "0",
// and a timestamp out of the date range as the number.
func formatTimestamp(ms int64) string {
	if ms == 0 {
		return "0"
	}

	t := time.UnixMilli(ms).UTC()
	if t.Year() < headLogMinYear || t.Year() > headLogMaxYear {
		return strconv.FormatInt(ms, 10)
	}

	return t.Format(headLogTimeLayout)
}

// headStatus returns the status name of a head, a head without a known status is "unknown".
func headStatus(head *catalog.LogRecord) string {
	if head.Status == nil {
		return "unknown"
	}

	return head.Status.String()
}

// isDeleted reports whether the head has a deletion time.
func isDeleted(head *catalog.LogRecord) bool {
	return deref(head.DeletedAt) != 0
}

// lastAppendedSegmentID returns the last appended segment id by the number of segments, or None.
func lastAppendedSegmentID(numberOfSegments uint32) string {
	if numberOfSegments == 0 {
		return "None"
	}

	return strconv.FormatUint(uint64(numberOfSegments-1), 10)
}
