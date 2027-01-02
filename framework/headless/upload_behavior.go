package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// UploadBehaviorName is the module that validates chosen files, manages queues, syncs standalone triggers, and takes chosen files back.
const UploadBehaviorName = "headless-upload"

// UploadPreviewBehaviorName is the demand-loaded module that renders CSP-safe data-URL image previews (strip, avatar, cover, and custom card thumbnails).
const UploadPreviewBehaviorName = "headless-upload-preview"

// UploadTransferBehaviorName is the demand-loaded module that owns XHR progress UI, transfer controls, and form-submit XHR progress, delegating async file pipelines to headless-upload-chunked.
const UploadTransferBehaviorName = "headless-upload-transfer"

// UploadChunkedBehaviorName is the demand-loaded module that implements direct multipart, presigned PUT, and resumable Upload-Offset chunked upload pipelines for headless-upload-transfer.
const UploadChunkedBehaviorName = "headless-upload-chunked"

// UploadFormBehaviorName is the demand-loaded module that streams form-mode FormData uploads over XHR and swaps same-URL 200 HTML responses in place.
const UploadFormBehaviorName = "headless-upload-form"

var (
	ensureUploadBehaviorOnce         sync.Once
	ensureUploadPreviewBehaviorOnce  sync.Once
	ensureUploadTransferBehaviorOnce sync.Once
	ensureUploadChunkedBehaviorOnce  sync.Once
	ensureUploadFormBehaviorOnce     sync.Once
)

func ensureUploadBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureUploadBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadBehaviorName, behaviorsFS.MustString("upload.js"),
			uiregistry.Markers("[data-hui-drop]", "[data-hui-drop-trigger]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-drop]"))
	})
}

func ensureUploadPreviewBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureUploadPreviewBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadPreviewBehaviorName, behaviorsFS.MustString("upload_preview.js"),
			uiregistry.Markers("[data-hui-drop-preview-for]", "[data-hui-drop-item-template]", "[data-hui-drop-removable]"))
	})
}

func ensureUploadTransferBehavior() {
	ensureUploadBehavior()
	uiregistry.RegisterBuiltinsOnce(&ensureUploadTransferBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadTransferBehaviorName, behaviorsFS.MustString("upload_transfer.js"),
			uiregistry.Markers("[data-hui-upload-mode]"),
			uiregistry.Requires(UploadBehaviorName))
	})
}

func ensureUploadChunkedBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureUploadChunkedBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadChunkedBehaviorName, behaviorsFS.MustString("upload_chunked.js"),
			uiregistry.Markers("[data-hui-upload-url]"))
	})
}

func ensureUploadFormBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureUploadFormBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadFormBehaviorName, behaviorsFS.MustString("upload_form.js"),
			uiregistry.Markers("[data-hui-upload-mode]"))
	})
}
