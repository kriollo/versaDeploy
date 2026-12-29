//go:build !unix

package monitor

import "os"

// The monitor only runs on Linux; versa itself also builds for Windows.
const noFollow = 0

func shareWithGroup(string, os.FileInfo) error { return nil }

func ownerOf(os.FileInfo) (uid int, ok bool) { return 0, false }

func keepGroup(string, os.FileInfo) {}
