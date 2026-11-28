//go:build !windows && !linux && !darwin

package download

import "os"

func publishNewFile(staged, final string) error { return os.Link(staged, final) }
