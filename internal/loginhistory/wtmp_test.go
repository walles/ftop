package loginhistory

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/walles/ftop/internal/assert"
)

const WTMP_TEST_BOOT = 1_800_000_000

type wtmpTestRecord struct {
	recordType uint16
	line       string
	user       string
	host       string
	seconds    int64 // After boot
}

func (r wtmpTestRecord) encode(recordSize int) []byte {
	encoded := make([]byte, recordSize)
	binary.NativeEndian.PutUint16(encoded[0:], r.recordType)
	binary.NativeEndian.PutUint32(encoded[4:], 12345) // PID
	copy(encoded[8:40], r.line)
	copy(encoded[44:76], r.user)
	copy(encoded[76:332], r.host)

	const microseconds = 987_654
	seconds := WTMP_TEST_BOOT + r.seconds
	if recordSize == 384 {
		binary.NativeEndian.PutUint32(encoded[340:], uint32(seconds))
		binary.NativeEndian.PutUint32(encoded[344:], microseconds)
	} else {
		binary.NativeEndian.PutUint64(encoded[344:], uint64(seconds))
		binary.NativeEndian.PutUint64(encoded[352:], microseconds)
	}

	return encoded
}

func encodeWtmp(recordSize int, records []wtmpTestRecord) []byte {
	var wtmp []byte
	for _, record := range records {
		wtmp = append(wtmp, record.encode(recordSize)...)
	}
	return wtmp
}

// Test with all record layouts
func assertWtmpUsers(t *testing.T, records []wtmpTestRecord, secondsAfterBoot int64, expected []string) {
	t.Helper()

	for _, recordSize := range []int{384, 400} {
		users, err := wtmpUsersAt(
			encodeWtmp(recordSize, records),
			time.Unix(WTMP_TEST_BOOT+secondsAfterBoot, 0),
			time.Unix(WTMP_TEST_BOOT, 0),
		)
		assert.Equal(t, err, nil)
		assert.SlicesEqual(t, users, expected)
	}
}

func TestWtmpLoginLogout(t *testing.T) {
	records := []wtmpTestRecord{
		{WTMP_USER_PROCESS, "pts/0", "johan", "10.1.6.120", 100},
		{WTMP_USER_PROCESS, "tty2", "anna", "", 150},
		{WTMP_DEAD_PROCESS, "pts/0", "", "", 200},
	}

	assertWtmpUsers(t, records, 99, []string{})
	assertWtmpUsers(t, records, 100, []string{"johan from 10.1.6.120"})
	assertWtmpUsers(t, records, 199, []string{"anna", "johan from 10.1.6.120"})
	assertWtmpUsers(t, records, 200, []string{"anna"})
	assertWtmpUsers(t, records, 9999, []string{"anna"})
}

func TestWtmpMissingLogout(t *testing.T) {
	records := []wtmpTestRecord{
		{WTMP_USER_PROCESS, "tty2", "johan", "", 100},
		{WTMP_USER_PROCESS, "tty2", "anna", "", 200},
	}

	assertWtmpUsers(t, records, 199, []string{"johan"})
	assertWtmpUsers(t, records, 200, []string{"anna"})
}

func TestWtmpIgnoresLoginsBeforeBoot(t *testing.T) {
	records := []wtmpTestRecord{
		{WTMP_USER_PROCESS, "pts/3", "johan", "10.1.6.120", -100},
	}

	assertWtmpUsers(t, records, 100, []string{})
}

func TestWtmpIgnoresOtherRecordTypes(t *testing.T) {
	const bootRecord = 2
	const loginPromptRecord = 6
	records := []wtmpTestRecord{
		{bootRecord, "~", "reboot", "6.8.0", 0},
		{loginPromptRecord, "tty3", "LOGIN", "", 50},
	}

	assertWtmpUsers(t, records, 100, []string{})
}

func TestWtmpSameUserTwice(t *testing.T) {
	records := []wtmpTestRecord{
		{WTMP_USER_PROCESS, "pts/0", "johan", ":0", 100},
		{WTMP_USER_PROCESS, "pts/1", "johan", ":0", 100},
	}

	assertWtmpUsers(t, records, 100, []string{"johan from :0"})
}

func TestWtmpHosts(t *testing.T) {
	records := []wtmpTestRecord{
		{WTMP_USER_PROCESS, "pts/0", "norbert", "mosh [29846]", 100},
		{WTMP_USER_PROCESS, "pts/1", "sneaky", "\x1b[31m\xff", 100},
		{WTMP_USER_PROCESS, "seat0", "johan", "login screen", 100},
	}

	assertWtmpUsers(t, records, 100, []string{
		"johan from login screen",
		"norbert from mosh",
		"sneaky from ?[31m?",
	})
}

// 25 records of 384 bytes take as much space as 24 records of 400 bytes
func TestWtmpAmbiguousFileSize(t *testing.T) {
	record := wtmpTestRecord{WTMP_USER_PROCESS, "pts/0", "johan", "10.1.6.120", 100}
	for recordSize, count := range map[int]int{384: 25, 400: 24} {
		wtmp := []byte(strings.Repeat(string(record.encode(recordSize)), count))
		assert.Equal(t, len(wtmp), 9600)

		layout, err := detectWtmpLayout(wtmp)
		assert.Equal(t, err, nil)
		assert.Equal(t, layout.recordSize, recordSize)
	}
}

func TestWtmpEmpty(t *testing.T) {
	assertWtmpUsers(t, nil, 100, []string{})
}

func TestWtmpUnknownFormat(t *testing.T) {
	_, err := wtmpUsersAt(make([]byte, 123), time.Unix(0, 0), time.Unix(0, 0))
	assert.Equal(t, err.Error(), "unknown wtmp format, file size is 123 bytes")
}

func TestParseBootTime(t *testing.T) {
	bootTime, err := parseBootTime("cpu  1 2 3\nctxt 456\nbtime 1800000000\nprocesses 789\n")
	assert.Equal(t, err, nil)
	assert.Equal(t, bootTime, time.Unix(1_800_000_000, 0))

	_, err = parseBootTime("cpu  1 2 3\n")
	assert.Equal(t, err.Error(), "no boot time in /proc/stat")
}
