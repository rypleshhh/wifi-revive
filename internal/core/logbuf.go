package core

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const defaultLogCapacity = 100

// LogBuffer хранит последние N событий в потокобезопасном кольцевом буфере.
type LogBuffer struct {
	mu      sync.Mutex
	cap     int
	entries []LogEntry
}

// NewLogBuffer создаёт кольцевой буфер заданной ёмкости.
func NewLogBuffer(capacity int) *LogBuffer {
	if capacity <= 0 {
		capacity = defaultLogCapacity
	}
	return &LogBuffer{
		cap:     capacity,
		entries: make([]LogEntry, 0, capacity),
	}
}

// Add добавляет запись в конец буфера, вытесняя самую старую при переполнении.
func (b *LogBuffer) Add(t time.Time, level, msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.entries) >= b.cap {
		copy(b.entries, b.entries[1:])
		b.entries[len(b.entries)-1] = LogEntry{
			Time:    t,
			Level:   level,
			Message: msg,
		}
		return
	}

	b.entries = append(b.entries, LogEntry{
		Time:    t,
		Level:   level,
		Message: msg,
	})
}

// Entries возвращает копию текущих записей от старых к новым.
func (b *LogBuffer) Entries() []LogEntry {
	b.mu.Lock()
	defer b.mu.Unlock()

	out := make([]LogEntry, len(b.entries))
	copy(out, b.entries)
	return out
}

// FormatText форматирует все записи для вывода или копирования диагностики.
func (b *LogBuffer) FormatText() string {
	entries := b.Entries()
	if len(entries) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, e := range entries {
		if i > 0 {
			sb.WriteByte('\n')
		}
		fmt.Fprintf(&sb, "%s [%s] %s", e.Time.Format("15:04:05"), e.Level, e.Message)
	}
	return sb.String()
}
