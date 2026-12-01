package process

import "time"

// RetryDelay is the shared restart backoff for managed child processes. It is
// intentionally platform-neutral: Windows and Unix use the same schedule so a
// plugin that crash-loops behaves identically everywhere.
func RetryDelay(failure int) time.Duration {
	switch {
	case failure <= 1:
		return time.Second
	case failure == 2:
		return 2 * time.Second
	case failure == 3:
		return 5 * time.Second
	case failure == 4:
		return 10 * time.Second
	default:
		return 30 * time.Second
	}
}
