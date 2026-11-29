package geminilive

import (
	"github.com/tyk-swe/olp/internal/domain/geminilifecycle"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// geminiLiveModality applies a Live frame's detail arrays to its usage.
func geminiLiveModality(u *wire.Usage, native *geminilifecycle.LiveUsage) {
	if u == nil {
		return
	}
	if audio, image := geminilifecycle.UsageDetails(native.PromptDetails); audio > 0 || image > 0 {
		if audio > 0 {
			u.AudioInputTokens = &audio
		}
		if image > 0 {
			u.ImageInputTokens = &image
		}
	}
	if audio, image := geminilifecycle.UsageDetails(native.CacheDetails); audio > 0 || image > 0 {
		if audio > 0 {
			u.CachedAudioInputTokens = &audio
		}
		if image > 0 {
			u.CachedImageInputTokens = &image
		}
	}
	if audio, image := geminilifecycle.UsageDetails(native.ResponseDetails); audio > 0 || image > 0 {
		if audio > 0 {
			u.AudioOutputTokens = &audio
		}
		if image > 0 {
			u.ImageOutputTokens = &image
		}
	}
}
