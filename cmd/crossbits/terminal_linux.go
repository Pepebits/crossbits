package main

import (
	"bufio"
	"io"
	"os"
	"os/signal"
	"syscall"
	"unsafe"
)

func termios(f *os.File, request uintptr, t *syscall.Termios) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(unsafe.Pointer(t))); e != 0 {
		return e
	}
	return nil
}

func isTerminal(f *os.File) bool {
	var t syscall.Termios
	return termios(f, syscall.TCGETS, &t) == nil
}

// readHidden reads one line with the echo off.
func readHidden(f *os.File) (string, error) {
	var old syscall.Termios
	if err := termios(f, syscall.TCGETS, &old); err != nil {
		return "", err
	}
	hidden := old
	hidden.Lflag &^= syscall.ECHO
	if err := termios(f, syscall.TCSETS, &hidden); err != nil {
		return "", err
	}
	defer termios(f, syscall.TCSETS, &old)
	// Ctrl+C must not leave the terminal without echo.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	type line struct {
		text string
		err  error
	}
	done := make(chan line, 1)
	go func() {
		text, err := bufio.NewReader(f).ReadString('\n')
		if err == io.EOF && text != "" {
			err = nil
		}
		done <- line{text, err}
	}()
	select {
	case l := <-done:
		return l.text, l.err
	case <-stop:
		return "", os.ErrProcessDone
	}
}
