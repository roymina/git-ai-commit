package ui

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// ANSI 颜色样式辅助函数。
func Color(code, text string) string {
	if !colorEnabled {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func Bold(text string) string   { return Color("1", text) }
func Dim(text string) string    { return Color("2", text) }
func Red(text string) string    { return Color("31", text) }
func Green(text string) string  { return Color("32", text) }
func Yellow(text string) string { return Color("33", text) }
func Cyan(text string) string   { return Color("36", text) }

// Spinner 在 stderr 上展示简洁的加载动画，不污染 stdout。
type Spinner struct {
	w       io.Writer
	msg     string
	enabled bool
	stopCh  chan struct{}
	doneCh  chan struct{}
	once    sync.Once
}

var spinnerFrames = []string{"|", "/", "-", "\\"}

// StartSpinner 启动一个非阻塞加载指示器。
func StartSpinner(msg string) *Spinner {
	s := &Spinner{
		w:       os.Stderr,
		msg:     msg,
		enabled: IsTerminal(os.Stderr),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
	}
	if !s.enabled {
		close(s.doneCh)
		return s
	}
	go s.run()
	return s
}

func (s *Spinner) run() {
	defer close(s.doneCh)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	i := 0
	for {
		select {
		case <-s.stopCh:
			fmt.Fprintf(s.w, "\r\x1b[K")
			return
		case <-ticker.C:
			frame := spinnerFrames[i%len(spinnerFrames)]
			i++
			fmt.Fprintf(s.w, "\r%s %s", Cyan(frame), s.msg)
		}
	}
}

// Stop 停止并清除加载指示器。
func (s *Spinner) Stop() {
	s.once.Do(func() {
		close(s.stopCh)
		<-s.doneCh
	})
}
