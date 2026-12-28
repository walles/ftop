package loginhistory

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Hard coded in glibc as well, see _PATH_WTMP in /usr/include/paths.h
const WTMP_PATH = "/var/log/wtmp"

// Record types, from "man utmp"
const (
	WTMP_USER_PROCESS = 7 // Somebody logged in
	WTMP_DEAD_PROCESS = 8 // Somebody logged out
	WTMP_MAX_TYPE     = 9
)

// Field offsets that are the same in all layouts, from struct utmp in
// /usr/include/bits/utmp.h
const (
	WTMP_LINE_OFFSET = 8
	WTMP_LINE_SIZE   = 32
	WTMP_USER_OFFSET = 44
	WTMP_USER_SIZE   = 32
	WTMP_HOST_OFFSET = 76
	WTMP_HOST_SIZE   = 256
)

type wtmpLayout struct {
	// sizeof(struct utmp)
	recordSize int

	// Reads ut_tv.tv_sec, the offset is offsetof(struct utmp, ut_tv.tv_sec)
	getSeconds func(record []byte) int64
}

var wtmpLayouts = []wtmpLayout{
	// Most architectures, both 32 and 64 bits. The time is 32 bits on all of
	// them:
	// https://github.com/bminor/glibc/blob/glibc-2.42/bits/utmp.h#L75-L81
	{
		recordSize: 384,
		getSeconds: func(record []byte) int64 {
			return int64(binary.NativeEndian.Uint32(record[340:]))
		},
	},

	// 64 bit ARM, where both the session ID and the time are 64 bits:
	// https://github.com/bminor/glibc/blob/glibc-2.42/bits/utmp.h#L83-L84
	//
	// Because __WORDSIZE_TIME64_COMPAT32 is 0 there:
	// https://github.com/bminor/glibc/blob/glibc-2.42/sysdeps/aarch64/bits/wordsize.h#L21
	{
		// The fields add up to 396 bytes. The compiler pads that to a multiple
		// of 8, to keep the 64 bit fields aligned.
		recordSize: 400,
		getSeconds: func(record []byte) int64 {
			return int64(binary.NativeEndian.Uint64(record[344:]))
		},
	},
}

// Find out who was logged in at the given time by reading the wtmp file.
//
// The timestamp must not be earlier than the last system boot.
//
// If the system clock has been changed since a login, that login can be
// missed. The wtmp file has only wall clock times, so we can't detect that.
func getUsersFromWtmp(timestamp time.Time) ([]string, error) {
	wtmp, err := os.ReadFile(WTMP_PATH)
	if err != nil {
		return nil, err
	}

	procStat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil, err
	}
	bootTime, err := parseBootTime(string(procStat))
	if err != nil {
		return nil, err
	}

	return wtmpUsersAt(wtmp, timestamp, bootTime)
}

// Get the system boot time from the contents of /proc/stat
func parseBootTime(procStat string) (time.Time, error) {
	for line := range strings.Lines(procStat) {
		value, found := strings.CutPrefix(line, "btime ")
		if !found {
			continue
		}

		seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("failed to parse boot time from <%q>: %w", line, err)
		}
		return time.Unix(seconds, 0), nil
	}

	return time.Time{}, fmt.Errorf("no boot time in /proc/stat")
}

// Logins from before bootTime are ignored. Nobody stays logged in through a
// reboot, but logouts are often not recorded when the system goes down.
func wtmpUsersAt(wtmp []byte, timestamp, bootTime time.Time) ([]string, error) {
	layout, err := detectWtmpLayout(wtmp)
	if err != nil {
		return nil, err
	}

	// Maps terminals to who was logged in there at the timestamp
	users := make(map[string]string)
	for record := range slices.Chunk(wtmp, layout.recordSize) {
		// Whole seconds, so that a process started by a login doesn't seem to
		// predate it
		recordTime := time.Unix(layout.getSeconds(record), 0)
		if recordTime.Before(bootTime) || recordTime.After(timestamp) {
			continue
		}

		terminal := wtmpString(record, WTMP_LINE_OFFSET, WTMP_LINE_SIZE)
		switch wtmpRecordType(record) {
		case WTMP_USER_PROCESS:
			username := wtmpString(record, WTMP_USER_OFFSET, WTMP_USER_SIZE)
			host := wtmpString(record, WTMP_HOST_OFFSET, WTMP_HOST_SIZE)
			if address := addressFromMetadata(terminal + " " + host); address != "" {
				username += " from " + address
			}
			users[terminal] = username

		case WTMP_DEAD_PROCESS:
			delete(users, terminal)
		}
	}

	unique := make(map[string]struct{})
	for _, user := range users {
		unique[user] = struct{}{}
	}
	return sortedKeys(unique), nil
}

// Goes by the contents and not by our own architecture, because 32 bit ARM
// binaries can run on 64 bit ARM systems.
func detectWtmpLayout(wtmp []byte) (*wtmpLayout, error) {
	for _, layout := range wtmpLayouts {
		if len(wtmp)%layout.recordSize != 0 {
			continue
		}

		// Reading with the wrong record size gets us types from the middle of
		// other fields
		validTypes := true
		for record := range slices.Chunk(wtmp, layout.recordSize) {
			if wtmpRecordType(record) > WTMP_MAX_TYPE {
				validTypes = false
				break
			}
		}
		if validTypes {
			return &layout, nil
		}
	}

	return nil, fmt.Errorf("unknown wtmp format, file size is %d bytes", len(wtmp))
}

func wtmpRecordType(record []byte) uint16 {
	return binary.NativeEndian.Uint16(record)
}

// Get a printable string from a fixed size, NUL padded field
func wtmpString(record []byte, offset, size int) string {
	field, _, _ := bytes.Cut(record[offset:offset+size], []byte{0})

	// Remote hosts can affect what's in here, don't let them send escape
	// sequences to our terminal
	return strings.Map(func(r rune) rune {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, string(field))
}
