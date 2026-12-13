package config

import (
	"strconv"
	"strings"
	"time"

	. "github.com/dubi-project/dubi-go/base"
)

// First returns the value of the first name present in section. Names match
// exactly first, then without regard to case.
func First(section Map, names ...string) (any, bool) {
	for _, name := range names {
		if value, ok := section[name]; ok {
			return value, true
		}
	}
	for _, name := range names {
		for key, value := range section {
			if strings.EqualFold(strings.TrimSpace(key), name) {
				return value, true
			}
		}
	}
	return nil, false
}

// Int64 reads an integer, a float (truncated) or a decimal string; anything
// else is 0.
func Int64(value any) int64 {
	switch item := value.(type) {
	case int:
		return int64(item)
	case int8:
		return int64(item)
	case int16:
		return int64(item)
	case int32:
		return int64(item)
	case int64:
		return item
	case uint:
		return int64(item)
	case uint64:
		return int64(item)
	case float64:
		return int64(item)
	case string:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(item), 10, 64)
		return parsed
	default:
		return 0
	}
}

// Bool reads a bool or a strconv.ParseBool string; anything else is false.
func Bool(value any) bool {
	switch item := value.(type) {
	case bool:
		return item
	case string:
		parsed, _ := strconv.ParseBool(strings.TrimSpace(item))
		return parsed
	default:
		return false
	}
}

// Duration reads a time.Duration, a number of seconds or a
// time.ParseDuration string.
func Duration(value any) (time.Duration, bool) {
	switch item := value.(type) {
	case time.Duration:
		return item, true
	case int:
		return time.Duration(item) * time.Second, true
	case int64:
		return time.Duration(item) * time.Second, true
	case float64:
		return time.Duration(item * float64(time.Second)), true
	case string:
		parsed, err := time.ParseDuration(strings.TrimSpace(item))
		return parsed, err == nil
	default:
		return 0, false
	}
}
