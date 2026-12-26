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
	dictateButtonLabel, dictateRecordingPhrase, dictateListeningPhrase    i18n.Phrase
	dictateReceivingPhrase, dictateLoadingPhrase, dictateLoadingPctPhrase i18n.Phrase
	dictateProcessingPhrase, dictateErrorPhrase, dictateTranscribing      i18n.Phrase
	dictateDictatedPhrase, dictateNoSpeechPhrase, dictateDeniedPhrase     i18n.Phrase
	dictateNoMicPhrase, dictateMicErrorPhrase, dictateFailedPhrase        i18n.Phrase
	defaultDictateButtonOnce                                              sync.Once
	defaultDictateButtonHTML                                              render.HTML
	dictateRegOnce                                                        sync.Once
	dictatePhrasesOnce                                                    sync.Once
)

func ensureDictateRegistered() {
	ensureCoreUI()
	dictateRegOnce.Do(func() {
		ensureDictatePhrases()
		registry.RegisterBuiltins(func() {
			_ = registry.RegisterStyle("ui-dictate", dictateCSS)
			_ = registry.RegisterTemplate(preset.DictateButtonTemplate, dictateButtonTemplate)
			_ = registry.RegisterBehavior("dictate-audio", dictateAssetsFS.MustString("dictate-audio.js"), registry.OnRequest())
			_ = registry.RegisterBehavior("dictate-ui", dictateAssetsFS.MustString("dictate-ui.js"), registry.OnRequest())
			_ = registry.RegisterBehavior(
				"dictate",
				dictateAssetsFS.MustString("dictate.js"),
				registry.Markers("[data-cui-dictate]"),
				registry.Requires("compute", "dictate-audio", "dictate-ui"),
				registry.Interactions(
					registry.Interaction{
						Event:    "click",
						Selector: "[data-cui-dictate-trigger]",
					},
				),
			)
		})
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
	})
}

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
	ensureDictatePhrases()
	return Button(ButtonConfig{
		Ctx:      ctx,
		Label:    dictateButtonLabel.Text(ctx),
		Icon:     icons.Mic,
		IconOnly: true,
		Variant:  ButtonGhost,
	})
}

func ensureDictatePhrases() {
	dictatePhrasesOnce.Do(func() {
		i18n.DefineTable(phraseDsts_dictate[:], packedPhrases_dictate)
	})
}

var phraseDsts_dictate = [...]*i18n.Phrase{
	&dictateButtonLabel,
	&dictateRecordingPhrase,
	&dictateListeningPhrase,
	&dictateReceivingPhrase,
	&dictateLoadingPhrase,
	&dictateLoadingPctPhrase,
	&dictateProcessingPhrase,
	&dictateErrorPhrase,
	&dictateTranscribing,
	&dictateDictatedPhrase,
	&dictateNoSpeechPhrase,
	&dictateDeniedPhrase,
	&dictateNoMicPhrase,
	&dictateMicErrorPhrase,
	&dictateFailedPhrase,
}

const packedPhrases_dictate = "\x1fui.dictate.label\x00Dictate\x1fui.dictate.recording\x00Recording\x1fui.dictate.listening\x00Listening…\x1fui.dictate.receiving\x00Receiving audio\x1fui.dictate.loading\x00Loading {{file}}…\x1fui.dictate.loading_pct\x00Loading {{file}} · {{pct}}%\x1fui.dictate.processing\x00Processing…\x1fui.dictate.error\x00Dictation error\x1fui.dictate.transcribing\x00Transcribing\x1fui.dictate.dictated\x00Dictated: {{text}}\x1fui.dictate.no_speech\x00No speech detected.\x1fui.dictate.denied\x00Microphone permission denied.\x1fui.dictate.no_mic\x00No microphone found.\x1fui.dictate.mic_error\x00Microphone error: {{error}}\x1fui.dictate.failed\x00Transcription failed: {{error}}\x1f"
