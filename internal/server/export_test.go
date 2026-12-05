package server

// SetMPDPlaybackRefill sets the playback limiter's refill rate for servers built
// after it, keeping its burst, and returns a function that restores it.
func SetMPDPlaybackRefill(rate float64) func() {
	previous := mpdPlaybackRate
	mpdPlaybackRate = rate
	return func() { mpdPlaybackRate = previous }
}
