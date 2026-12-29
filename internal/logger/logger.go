package logger

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Level represents log level
type Level string

const (
	LevelDebug   Level = "DEBUG"
	LevelInfo    Level = "INFO"
	LevelWarning Level = "WARNING"
	LevelError   Level = "ERROR"
	LevelSuccess Level = "SUCCESS"
)

// Entry represents a log entry
type Entry struct {
	Timestamp time.Time `json:"timestamp"`
	Level     Level     `json:"level"`
	Message   string    `json:"message"`
}

// Logger handles logging to console and file
type Logger struct {
	mu          sync.Mutex
	file        *os.File
	extraWriter io.Writer // additional writer (used by TUI for streaming)
	verbose     bool
	debug       bool
	parent      *Logger   // set by Tee: entries go on to it
	tee         io.Writer // set by Tee: plain timestamped copy of every entry
}

// Tee returns a logger that writes every entry to l and a plain, timestamped copy to
// w (the deploy log kept on the server). Safe for concurrent use.
func (l *Logger) Tee(w io.Writer) *Logger {
	return &Logger{parent: l, tee: w, verbose: l.verbose, debug: l.debug}
}

// OpenLogFile opens path for appending, creating the file and its folder if needed.
func OpenLogFile(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, fmt.Errorf("cannot create the folder of log file %s: %w", path, err)
	}
	// 0600: logs carry hook commands, which may hold interpolated ${SECRETS}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot open log file %s: %w", path, err)
	}
	return f, nil
}

// NewLogger creates a new logger
func NewLogger(logFilePath string, verbose, debug bool) (*Logger, error) {
	var file *os.File
	var err error

	if logFilePath != "" {
		if file, err = OpenLogFile(logFilePath); err != nil {
			return nil, err
		}
	}

	return &Logger{
		file:    file,
		verbose: verbose,
		debug:   debug,
	}, nil
}

// Close closes the log file
func (l *Logger) Close() error {
	if l.file != nil {
		return l.file.Close()
	}
	return nil
}

// log writes a log entry
func (l *Logger) log(level Level, format string, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	if l.parent != nil {
		l.mu.Lock()
		fmt.Fprintf(l.tee, "%s %s %s\n", time.Now().Format("15:04:05"), level, message)
		l.mu.Unlock()
		l.parent.log(level, "%s", message)
		return
	}

	entry := Entry{
		Timestamp: time.Now().UTC(),
		Level:     level,
		Message:   message,
	}

	l.mu.Lock()
	// Write to file as JSON
	if l.file != nil {
		data, _ := json.Marshal(entry)
		_, _ = l.file.Write(data)
		_, _ = l.file.Write([]byte("\n"))
	}
	l.mu.Unlock()

	// Write to console with formatting
	l.writeConsole(level, message)
}

// NewTUILogger creates a logger that streams formatted lines to w instead of stdout.
// File logging is disabled; only the provided writer receives output.
func NewTUILogger(w io.Writer, verbose, debug bool) *Logger {
	return &Logger{extraWriter: w, verbose: verbose, debug: debug}
}

// writeConsole writes formatted output to console
func (l *Logger) writeConsole(level Level, message string) {
	var prefix string
	var color string

	switch level {
	case LevelDebug:
		if !l.debug {
			return
		}
		prefix = "[DEBUG]"
		color = "\033[36m" // Cyan
	case LevelInfo:
		prefix = "[INFO]"
		color = "\033[34m" // Blue
	case LevelWarning:
		prefix = "[WARN]"
		color = "\033[33m" // Yellow
	case LevelError:
		prefix = "[ERROR]"
		color = "\033[31m" // Red
	case LevelSuccess:
		prefix = "[✓]"
		color = "\033[32m" // Green
	}

	if l.extraWriter != nil {
		fmt.Fprintf(l.extraWriter, "%s %s\n", prefix, message)
		return
	}
	reset := "\033[0m"
	fmt.Printf("%s%s%s %s\n", color, prefix, reset, message)
}

// Debug logs a debug message
func (l *Logger) Debug(format string, args ...interface{}) {
	if !l.debug {
		return
	}
	l.log(LevelDebug, format, args...)
}

// Info logs an info message
func (l *Logger) Info(format string, args ...interface{}) {
	l.log(LevelInfo, format, args...)
}

// Warning logs a warning message
func (l *Logger) Warning(format string, args ...interface{}) {
	l.log(LevelWarning, format, args...)
}

// Warn is an alias for Warning
func (l *Logger) Warn(format string, args ...interface{}) {
	l.log(LevelWarning, format, args...)
}

// Error logs an error message
func (l *Logger) Error(format string, args ...interface{}) {
	l.log(LevelError, format, args...)
}

// Success logs a success message
func (l *Logger) Success(format string, args ...interface{}) {
	l.log(LevelSuccess, format, args...)
}
