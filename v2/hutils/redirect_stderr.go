//go:build !windows

package hutils

import (
	"os"
	"runtime/debug"
)

// RedirectStderr keeps the behaviour of libbox.RedirectStderr, which
// sing-box 1.14 made private: crash output goes to path, and a previous
// non-empty file is kept as path+".old".
func RedirectStderr(path string) error {
	if stats, err := os.Stat(path); err == nil && stats.Size() > 0 {
		_ = os.Rename(path, path+".old")
	}
	outputFile, err := os.Create(path)
	if err != nil {
		return err
	}
	err = debug.SetCrashOutput(outputFile, debug.CrashOptions{})
	if err != nil {
		outputFile.Close()
		os.Remove(outputFile.Name())
		return err
	}
	return outputFile.Close()
}
