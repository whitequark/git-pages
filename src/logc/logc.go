package logc

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"time"
)

func log(ctx context.Context, level slog.Level, msg string) {
	if ctx == nil {
		ctx = context.Background()
	}
	logger := slog.Default()
	if !logger.Enabled(ctx, level) {
		return
	}

	var pcs [1]uintptr
	// skip [runtime.Callers, this method, method calling this method]
	runtime.Callers(3, pcs[:])

	record := slog.NewRecord(time.Now(), level, strings.TrimRight(msg, "\n"), pcs[0])
	logger.Handler().Handle(ctx, record)
}

func Debugln(ctx context.Context, v ...any) {
	log(ctx, slog.LevelDebug, fmt.Sprintln(v...))
}

func Debugf(ctx context.Context, format string, v ...any) {
	log(ctx, slog.LevelDebug, fmt.Sprintf(format, v...))
}

func Printf(ctx context.Context, format string, v ...any) {
	log(ctx, slog.LevelInfo, fmt.Sprintf(format, v...))
}

func Println(ctx context.Context, v ...any) {
	log(ctx, slog.LevelInfo, fmt.Sprintln(v...))
}

func Warnf(ctx context.Context, format string, v ...any) {
	log(ctx, slog.LevelWarn, fmt.Sprintf(format, v...))
}

func Warnln(ctx context.Context, v ...any) {
	log(ctx, slog.LevelWarn, fmt.Sprintln(v...))
}

func Fatalf(ctx context.Context, format string, v ...any) {
	log(ctx, slog.LevelError, fmt.Sprintf(format, v...))
	os.Exit(1)
}

func Fatalln(ctx context.Context, v ...any) {
	log(ctx, slog.LevelError, fmt.Sprintln(v...))
	os.Exit(1)
}
