package util

import (
	"errors"
	"github.com/olebedev/when"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	errInvalidDuration = errors.New("unable to parse duration")
	errTimeInPast      = errors.New("time is in the past")
	ignoredSecsRegex   = regexp.MustCompile(`^:[0-5]\d\b`) // Seconds after a time like "10:30"
	durationStrRegex   = regexp.MustCompile(`(?i)^(\d+)\s*(d|days?|h|hours?|m|mins?|minutes?|s|secs?|seconds?)$`)
)

const (
	timestampFormat = "2006-01-02T15:04:05.999Z07:00" // Like RFC3339, but with milliseconds
)

// FormatTime formats a time.Time in a RFC339-like format that includes milliseconds
func FormatTime(t time.Time) string {
	return t.Format(timestampFormat)
}

// ParseFutureTime parses a date/time string to a time.Time. It supports unix timestamps, durations
// and natural language dates
func ParseFutureTime(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	t, err := parseUnixTime(s, now)
	if err == nil {
		return t, nil
	}
	t, err = parseFromDuration(s, now)
	if err == nil {
		return t, nil
	}
	t, err = parseRFC3339Time(s, now)
	if err == nil {
		return t, nil
	} else if errors.Is(err, errTimeInPast) {
		return time.Time{}, err // Well-formed but expired; do not let the natural-language parser reinterpret it
	}
	t, err = parseNaturalTime(s, now)
	if err == nil {
		return t, nil
	}
	return time.Time{}, errInvalidDuration
}

// parseRFC3339Time is a parser for time formatted following RFC 3339
func parseRFC3339Time(s string, now time.Time) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, errInvalidDuration
	}
	if !t.After(now) {
		return time.Time{}, errTimeInPast
	}
	return t, nil
}

// ParseDateOrTime parses a date (YYYY-MM-DD, midnight UTC) or an RFC 3339 timestamp to a time.Time
func ParseDateOrTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

// ParseDuration is like time.ParseDuration, except that it also understands days (d), which
// translates to 24 hours, e.g. "2d" or "20h".
func ParseDuration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err == nil {
		return d, nil
	}
	matches := durationStrRegex.FindStringSubmatch(s)
	if matches != nil {
		number, err := strconv.Atoi(matches[1])
		if err != nil {
			return 0, errInvalidDuration
		}
		switch unit := strings.ToLower(matches[2][0:1]); unit {
		case "d":
			return time.Duration(number) * 24 * time.Hour, nil
		case "h":
			return time.Duration(number) * time.Hour, nil
		case "m":
			return time.Duration(number) * time.Minute, nil
		case "s":
			return time.Duration(number) * time.Second, nil
		default:
			return 0, errInvalidDuration
		}
	}
	return 0, errInvalidDuration
}

// FormatDuration formats a time.Duration into a human-readable string, e.g. "2d", "20h", "30m", "40s".
// It rounds to the largest unit that is not zero, thereby effectively rounding down.
func FormatDuration(d time.Duration) string {
	if d >= 24*time.Hour {
		return strconv.Itoa(int(d/(24*time.Hour))) + "d"
	}
	if d >= time.Hour {
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	if d >= time.Minute {
		return strconv.Itoa(int(d/time.Minute)) + "m"
	}
	if d >= time.Second {
		return strconv.Itoa(int(d/time.Second)) + "s"
	}
	return "0s"
}

func parseFromDuration(s string, now time.Time) (time.Time, error) {
	d, err := ParseDuration(s)
	if err == nil {
		return now.Add(d), nil
	}
	return time.Time{}, errInvalidDuration
}

func parseUnixTime(s string, now time.Time) (time.Time, error) {
	t, err := strconv.Atoi(s)
	if err != nil {
		return time.Time{}, err
	} else if int64(t) < now.Unix() {
		return time.Time{}, errInvalidDuration
	}
	return time.Unix(int64(t), 0).UTC(), nil
}

func parseNaturalTime(s string, now time.Time) (time.Time, error) {
	t, err := parseWhen(s, now)
	if err != nil || t.After(now) {
		return t, err
	}
	// Hack: If the time is parsable, but not in the future,
	// simply append "tomorrow, " to it.
	t, err = parseWhen("tomorrow, "+s, now)
	if err != nil || t.After(now) {
		return t, err
	}
	return time.Time{}, errInvalidDuration
}

// parseWhen parses s with the "when" library, which may understand only a part of s. If it leaves out a
// number, the result is not what the user wrote, e.g. "2027-05-05 10:00" is read as the time "05-05".
// Seconds are the exception: "10:30:15" has always been accepted as "10:30".
func parseWhen(s string, now time.Time) (time.Time, error) {
	r, err := when.EN.Parse(s, now) // returns "nil, nil" if no matches!
	if err != nil || r == nil {
		return time.Time{}, errInvalidDuration
	}
	before, after := s[:r.Index], ignoredSecsRegex.ReplaceAllString(s[r.Index+len(r.Text):], "")
	if strings.ContainsAny(before+after, "0123456789") {
		return time.Time{}, errInvalidDuration
	}
	return r.Time, nil
}
