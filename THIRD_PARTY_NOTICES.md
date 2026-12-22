# Third-party notices

## WebMCP polyfill

`@w3c/webmcp-polyfill@0.1.1` is copyright 2026 World Wide Web Consortium
and distributed under Apache-2.0. The unmodified standalone browser bundle
and its license are in `framework/experimental/webmcp/vendor/webmcp-polyfill`.

- [Upstream release](https://github.com/w3c-oss/webmcp-polyfill/releases/tag/v0.1.1)
- [npm release archive](https://registry.npmjs.org/@w3c/webmcp-polyfill/-/webmcp-polyfill-0.1.1.tgz)
- Archive integrity: `sha512-oIVCnVLd8pEvf8dPoU1j5SizqMi01LDeg4He0gfDRr34Krq64FA8J6CBELFKVfrmF0C3OfXehFVAgDRFqQZ8LQ==`

## SQLite WebAssembly build

`@sqlite.org/sqlite-wasm@3.55.0-build1` is distributed under Apache-2.0.
SQLite itself is in the public domain. The unmodified `dist/sqlite3.wasm` of
the package and its license are in `internal/wasmhost/vendor`. Every build made
with `gofastr build --target` holds a copy of `sqlite3.wasm`.

- [Repository](https://github.com/sqlite/sqlite-wasm)
- [npm release archive](https://registry.npmjs.org/@sqlite.org/sqlite-wasm/-/sqlite-wasm-3.55.0-build1.tgz)
- Archive integrity: `sha512-2ajHNbyUy2uYQRSRJzHOV/AofeV2Cf0EuXg/3oCvlvJa7QXurx2BEn5YiDsCpnUcilXbtc178Tf5um1ZpYZ5BA==`
- `sqlite3.wasm` SHA-256: `179b9ead9276152427a51ff88a9e670fb35a13ff432713f9fdf0a4788ecdb3b5`

## Feather icons

Repository: https://github.com/feathericons/feather

Commit: `3dc050d97405062eba78aa57115c0a15c63abdaa`

Source and license first retrieved: 2026-10-24T22:26:54Z. Per-icon download dates,
URLs, local mappings and SHA-256 hashes are recorded in
`framework/ui/icons/sources.json`. Vendored SVG bytes are unmodified.
The generator extracts geometry and normalizes XML serialization.

Include the following upstream notice when redistributing the corresponding
artwork or generated drawing data. It is also retained in
`framework/ui/icons/LICENSE.feather` and the generated Go header.

The MIT License (MIT)

Copyright (c) 2013-2023 Cole Bemis

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## Lucide icons

Repository: https://github.com/lucide-icons/lucide

Commit: `7faf87628a1ad6175975bc595344337ce14a7db4`

Source and license first retrieved: 2026-10-25T05:59:29Z. Per-icon download dates,
URLs, local mappings and SHA-256 hashes are recorded in
`framework/ui/icons/sources.json`. Vendored SVG bytes are unmodified.
The generator extracts geometry and normalizes XML serialization.

Include the following upstream notice when redistributing the corresponding
artwork or generated drawing data. It is also retained in
`framework/ui/icons/LICENSE.lucide` and the generated Go header.

ISC License

Copyright (c) 2026 Lucide Icons and Contributors

Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.

---

The following Lucide icons are derived from the Feather project:

airplay, alert-circle, alert-octagon, alert-triangle, aperture, arrow-down-circle, arrow-down-left, arrow-down-right, arrow-down, arrow-left-circle, arrow-left, arrow-right-circle, arrow-right, arrow-up-circle, arrow-up-left, arrow-up-right, arrow-up, at-sign, calendar, cast, check, chevron-down, chevron-left, chevron-right, chevron-up, chevrons-down, chevrons-left, chevrons-right, chevrons-up, circle, clipboard, clock, code, columns, command, compass, corner-down-left, corner-down-right, corner-left-down, corner-left-up, corner-right-down, corner-right-up, corner-up-left, corner-up-right, crosshair, database, divide-circle, divide-square, dollar-sign, download, external-link, feather, frown, hash, headphones, help-circle, info, italic, key, layout, life-buoy, link-2, link, loader, lock, log-in, log-out, maximize, meh, minimize, minimize-2, minus-circle, minus-square, minus, monitor, moon, more-horizontal, more-vertical, move, music, navigation-2, navigation, octagon, pause-circle, percent, plus-circle, plus-square, plus, power, radio, rss, search, server, share, shopping-bag, sidebar, smartphone, smile, square, table-2, tablet, target, terminal, trash-2, trash, triangle, tv, type, upload, x-circle, x-octagon, x-square, x, zoom-in, zoom-out

The MIT License (MIT) (for the icons listed above)

Copyright (c) 2013-present Cole Bemis

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## Unicode locale and calendar data

GoFastr generates locale data from CLDR 47 and derives Umm al-Qura month
starts and Persian leap corrections from ICU 77.1.
[CLDR license](https://raw.githubusercontent.com/unicode-org/cldr-json/47.0.0/LICENSE), [ICU license](https://raw.githubusercontent.com/unicode-org/icu/release-77-1/LICENSE).

UNICODE LICENSE V3

COPYRIGHT AND PERMISSION NOTICE

Copyright © 2016-2025 Unicode, Inc. (ICU)
Copyright © 2015-2024 Unicode, Inc. (CLDR)

NOTICE TO USER: Carefully read the following legal agreement. BY
DOWNLOADING, INSTALLING, COPYING OR OTHERWISE USING DATA FILES, AND/OR
SOFTWARE, YOU UNEQUIVOCALLY ACCEPT, AND AGREE TO BE BOUND BY, ALL OF THE
TERMS AND CONDITIONS OF THIS AGREEMENT. IF YOU DO NOT AGREE, DO NOT
DOWNLOAD, INSTALL, COPY, DISTRIBUTE OR USE THE DATA FILES OR SOFTWARE.

Permission is hereby granted, free of charge, to any person obtaining a
copy of data files and any associated documentation (the "Data Files") or
software and any associated documentation (the "Software") to deal in the
Data Files or Software without restriction, including without limitation
the rights to use, copy, modify, merge, publish, distribute, and/or sell
copies of the Data Files or Software, and to permit persons to whom the
Data Files or Software are furnished to do so, provided that either (a)
this copyright and permission notice appear with all copies of the Data
Files or Software, or (b) this copyright and permission notice appear in
associated Documentation.

THE DATA FILES AND SOFTWARE ARE PROVIDED "AS IS", WITHOUT WARRANTY OF ANY
KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT OF
THIRD PARTY RIGHTS.

IN NO EVENT SHALL THE COPYRIGHT HOLDER OR HOLDERS INCLUDED IN THIS NOTICE
BE LIABLE FOR ANY CLAIM, OR ANY SPECIAL INDIRECT OR CONSEQUENTIAL DAMAGES,
OR ANY DAMAGES WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS,
WHETHER IN AN ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION,
ARISING OUT OF OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THE DATA
FILES OR SOFTWARE.

Except as contained in this notice, the name of a copyright holder shall
not be used in advertising or otherwise to promote the sale, use or other
dealings in these Data Files or Software without prior written
authorization of the copyright holder.

SPDX-License-Identifier: Unicode-3.0
