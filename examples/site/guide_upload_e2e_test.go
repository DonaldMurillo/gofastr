package main

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestUploadPickAndDrop(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	for _, slug := range []string{"fileupload", "dropzone"} {
		var got string
		if err := chromedp.Do(ctx, chromedp.Navigate(base+"/components/"+slug), pageReady(),
			waitModule(`!!window.__gofastr?.loadedModules?.['headless-upload'] && !!window.__gofastr.loadedModules.headless`),
			chromedptest.EvalInto(`(() => {
				const input = document.querySelector('#guide-upload-err,#guide-dz-err');
				const root = input.closest('[data-hui-drop]');
				const box = input.closest('[data-hui-field]');
				const other = document.createElement('p');
				other.id = 'other-error';
				other.setAttribute('data-hui-field-error', '');
				other.textContent = 'unrelated';
				box.append(other);

				const choose = (drop, name, type, size = 1) => {
					const dt = new DataTransfer();
					dt.items.add(new File([new Uint8Array(size)], name, {type}));
					if (drop) {
						root.dispatchEvent(new DragEvent('drop', {bubbles: true, dataTransfer: dt}));
					} else {
						input.files = dt.files;
						input.dispatchEvent(new Event('change', {bubbles: true}));
					}
				};
				const error = () => document.getElementById(input.id + '-error');
				const name = input.multiple ? 'image.png' : 'cert.PEM';
				if (!error()) return 'missing server error';
				choose(false, name, 'image/png');
				if (error() || !other.isConnected) return 'wrong server error cleared';

				for (const drop of [true, false]) {
					for (const args of [['wrong.exe', 'application/octet-stream'], ['large.pem', 'image/png', 6*1048576]]) {
						choose(drop, ...args);
						if (input.files.length || !error()?.hasAttribute('data-hui-drop-error') || root.querySelector('li'))
							return 'accepted ' + args[0];
					}
					choose(drop, name, 'image/png');
					const refs = input.getAttribute('aria-describedby') || '';
					if (!other.isConnected || error() || input.getAttribute('aria-invalid') === 'true' || refs.includes('-error'))
						return 'stale error';
					if (input.multiple && !refs.includes('-help')) return 'lost help';
					if (root.querySelectorAll('li').length !== 1 || root.querySelector('li').textContent !== name)
						return 'wrong list';
					if (getComputedStyle(root.querySelector('[data-hui-drop-status]')).clipPath === 'none')
						return 'announcement duplicates the visible list';
				}

				input.accept = '.tar.gz, text/csv, image/*';
				choose(false, 'backup.TAR.GZ', '');
				if (!input.files.length) return 'empty MIME';
				choose(false, 'backup.gz', 'application/gzip');
				if (input.files.length) return 'partial extension';
				for (const [accept, name, type, kept] of [
					['image/*', 'photo.heic', '', true],
					['image/*', 'notes.txt', 'text/plain', false],
					['.pdf', 'notes', '', false],
					['*/*', 'notes.txt', 'text/plain', true],
					['pdf', 'notes.txt', 'text/plain', true],
					['pdf, .png', 'notes.txt', 'text/plain', false],
				]) {
					input.accept = accept;
					choose(false, name, type);
					if (!!input.files.length !== kept) return accept + ' with ' + name + ' kept ' + !kept;
				}
				input.accept = 'text/csv';
				const fresh = input.cloneNode();
				input.replaceWith(fresh);
				const dt = new DataTransfer();
				dt.items.add(new File(['a'], 'test.csv', {type: 'text/csv'}));
				fresh.files = dt.files;
				fresh.dispatchEvent(new Event('change', {bubbles: true}));
				if (!fresh.files.length || !other.isConnected || error()) return 'replacement input';
				return 'ok';
			})()`, &got)); err != nil {
			t.Fatal(err)
		}
		if got != "ok" {
			t.Errorf("%s: %s", slug, got)
		}
	}
}
