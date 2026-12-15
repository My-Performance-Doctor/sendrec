package server

// SetMPDPlaybackRefill sets the playback limiter's refill rate for servers built
// after it, keeping its burst, and returns a function that restores it.
func SetMPDPlaybackRefill(rate float64) func() {
	previous := mpdPlaybackRate
	mpdPlaybackRate = rate
	return func() { mpdPlaybackRate = previous }
}

// SetVideoRefill sets the /api/videos limiter's refill rate for servers built
// after it, keeping its burst, and returns a function that restores it.
func SetVideoRefill(rate float64) func() {
	previous := videoRate
	videoRate = rate
	return func() { videoRate = previous }
}

// SetMPDStableRefill sets both stable playback limiters' refill rates for
// servers built after it, keeping their bursts, and returns a function that
// restores them.
func SetMPDStableRefill(rate float64) func() {
	token, miss := mpdStableTokenRate, mpdStableMissRate
	mpdStableTokenRate, mpdStableMissRate = rate, rate
	return func() { mpdStableTokenRate, mpdStableMissRate = token, miss }
}
