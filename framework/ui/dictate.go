package ui

import (
	"context"
	_ "embed"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	gofastrruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/internal/gzembed"
)

//go:generate go run ../../internal/gzembed/cmd/packembed -out dictate_assets.tar.gz dictate.js dictate-audio.js dictate-ui.js

//go:embed dictate_assets.tar.gz
var dictateAssetsTarGZ []byte

var dictateAssetsFS = &gzembed.TarFS{DataPtr: &dictateAssetsTarGZ}

var (
	dictateJS      = dictateAssetsFS.MustString("dictate.js")
	dictateAudioJS = dictateAssetsFS.MustString("dictate-audio.js")
	dictateUIJS    = dictateAssetsFS.MustString("dictate-ui.js")
)

var (
	dictateButtonLabel       = i18n.Define("ui.dictate.label", "Dictate")
	dictateRecordingPhrase   = i18n.Define("ui.dictate.recording", "Recording")
	dictateListeningPhrase   = i18n.Define("ui.dictate.listening", "Listening…")
	dictateReceivingPhrase   = i18n.Define("ui.dictate.receiving", "Receiving audio")
	dictateLoadingPhrase     = i18n.Define("ui.dictate.loading", "Loading {{file}}…")
	dictateLoadingPctPhrase  = i18n.Define("ui.dictate.loading_pct", "Loading {{file}} · {{pct}}%")
	dictateProcessingPhrase  = i18n.Define("ui.dictate.processing", "Processing…")
	dictateErrorPhrase       = i18n.Define("ui.dictate.error", "Dictation error")
	dictateTranscribing      = i18n.Define("ui.dictate.transcribing", "Transcribing")
	dictateDictatedPhrase    = i18n.Define("ui.dictate.dictated", "Dictated: {{text}}")
	dictateNoSpeechPhrase    = i18n.Define("ui.dictate.no_speech", "No speech detected.")
	dictateDeniedPhrase      = i18n.Define("ui.dictate.denied", "Microphone permission denied.")
	dictateNoMicPhrase       = i18n.Define("ui.dictate.no_mic", "No microphone found.")
	dictateMicErrorPhrase    = i18n.Define("ui.dictate.mic_error", "Microphone error: {{error}}")
	dictateFailedPhrase      = i18n.Define("ui.dictate.failed", "Transcription failed: {{error}}")
	defaultDictateButtonOnce sync.Once
	defaultDictateButtonHTML render.HTML
)

func dictateButtonTemplate(ctx context.Context) render.HTML {
	if !hasActiveTranslator(ctx) {
		defaultDictateButtonOnce.Do(func() {
			defaultDictateButtonHTML = renderDictateButtonTemplate(context.Background())
		})
		return defaultDictateButtonHTML
	}
	return renderDictateButtonTemplate(ctx)
}

func renderDictateButtonTemplate(ctx context.Context) render.HTML {
	return Button(ButtonConfig{
		Ctx:      ctx,
		Label:    dictateButtonLabel.Text(ctx),
		Icon:     icons.Mic,
		IconOnly: true,
		Variant:  ButtonGhost,
	})
}

func init() {
	gofastrruntime.RegisterStrings(
		dictateButtonLabel,
		dictateRecordingPhrase,
		dictateListeningPhrase,
		dictateReceivingPhrase,
		dictateLoadingPhrase,
		dictateLoadingPctPhrase,
		dictateProcessingPhrase,
		dictateErrorPhrase,
		dictateTranscribing,
		dictateDictatedPhrase,
		dictateNoSpeechPhrase,
		dictateDeniedPhrase,
		dictateNoMicPhrase,
		dictateMicErrorPhrase,
		dictateFailedPhrase,
	)
}

var (
	_ = registry.RegisterTemplate(preset.DictateButtonTemplate, dictateButtonTemplate)
	_ = registry.RegisterBehavior("dictate-audio", dictateAudioJS, registry.OnRequest())
	_ = registry.RegisterBehavior("dictate-ui", dictateUIJS, registry.OnRequest())
	_ = registry.RegisterBehavior(
		"dictate",
		dictateJS,
		registry.Markers("[data-cui-dictate]"),
		registry.Requires("compute", "dictate-audio", "dictate-ui"),
		registry.Interactions(
			registry.Interaction{
				Event:    "click",
				Selector: "[data-cui-dictate-trigger]",
			},
		),
	)
)
