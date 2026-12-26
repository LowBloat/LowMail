# Third-party notices

LowMail is licensed under the [GNU Affero General Public License, version 3 only](LICENSE). It contains the work of others listed here, which stays under the licence it was published with. The packages also carry `THIRD_PARTY_LICENSES.txt`, with the licence texts of the Go modules and npm packages in them, written by `tools/licenses` when they are built.

## Code translated into LowMail

These Go files, and the setup script, follow the code, the rules or the tables of other projects closely enough to carry their notices. Several of the projects offer a choice of licences ("MIT or Apache-2.0"); LowMail uses them under the MIT licence, whose text is below.

| Project | What comes from it | Copyright |
| --- | --- | --- |
| [mail-parser](https://github.com/stalwartlabs/mail-parser) 1.0.0 (MIT or Apache-2.0) | `internal/mailparse`: the rules for broken messages and the subject prefixes, which are also in `internal/threads/subject.go` | Copyright (c) 2020 Stalwart Labs LLC <hello@stalw.art> |
| [mail-builder](https://github.com/stalwartlabs/mail-builder) 2.0.0 (MIT or Apache-2.0) | `internal/compose/header.go` and `internal/compose/part.go`: how header fields are folded and encoded, and the choice of a part's encoding | Copyright (c) 2020 Stalwart Labs LLC <hello@stalw.art> |
| [ammonia](https://github.com/rust-ammonia/ammonia) 4.2.4 (MIT or Apache-2.0) | `internal/sanitize/sanitize.go`: the lists of allowed elements, attributes and address schemes, and those of SVG and MathML elements | Copyright (c) 2015-2022 The ammonia Developers |
| [linkify](https://github.com/robinst/linkify) 0.10.0 (MIT or Apache-2.0) | `internal/sanitize/linkify.go`: finding addresses in text | Copyright (c) 2017 Robin Stocker |
| [html2text](https://github.com/jugglerchris/rust-html2text) 0.16.7 (MIT) | `internal/sanitize/text.go`, `table.go` and `wrap.go`: HTML as plain text | Copyright (c) 2016 Chris Emerson |
| [unicode-width](https://github.com/unicode-rs/unicode-width) 0.2.2 (MIT or Apache-2.0) | `internal/sanitize/width.go`: how wide a character is | Copyright (c) 2015 The Rust Project Developers |
| [Tauri](https://github.com/tauri-apps/tauri) 2.12 (MIT or Apache-2.0) | `packaging/windows/installer.nsi`: modelled on the template of its Windows setup | Copyright (c) 2017 - Present Tauri Apps Contributors |

The MIT licence, for each of them with the copyright notice above:

```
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
```

## Fonts and icons in the interface

The built interface, which both programs embed, contains these files.

### Inter

The font files `inter-*.woff2`, from the npm package `@fontsource-variable/inter`, unchanged. Copyright 2016 The Inter Project Authors.

```
Copyright 2016 The Inter Project Authors (https://github.com/rsms/inter) Inter-Italic[opsz,wght].ttf: Copyright 2016 The Inter Project Authors (https://github.com/rsms/inter)

This Font Software is licensed under the SIL Open Font License, Version 1.1.
This license is copied below, and is also available with a FAQ at:
http://scripts.sil.org/OFL


-----------------------------------------------------------
SIL OPEN FONT LICENSE Version 1.1 - 26 February 2007
-----------------------------------------------------------

PREAMBLE
The goals of the Open Font License (OFL) are to stimulate worldwide
development of collaborative font projects, to support the font creation
efforts of academic and linguistic communities, and to provide a free and
open framework in which fonts may be shared and improved in partnership
with others.

The OFL allows the licensed fonts to be used, studied, modified and
redistributed freely as long as they are not sold by themselves. The
fonts, including any derivative works, can be bundled, embedded,
redistributed and/or sold with any software provided that any reserved
names are not used by derivative works. The fonts and derivatives,
however, cannot be released under any other type of license. The
requirement for fonts to remain under this license does not apply
to any document created using the fonts or their derivatives.

DEFINITIONS
"Font Software" refers to the set of files released by the Copyright
Holder(s) under this license and clearly marked as such. This may
include source files, build scripts and documentation.

"Reserved Font Name" refers to any names specified as such after the
copyright statement(s).

"Original Version" refers to the collection of Font Software components as
distributed by the Copyright Holder(s).

"Modified Version" refers to any derivative made by adding to, deleting,
or substituting -- in part or in whole -- any of the components of the
Original Version, by changing formats or by porting the Font Software to a
new environment.

"Author" refers to any designer, engineer, programmer, technical
writer or other person who contributed to the Font Software.

PERMISSION & CONDITIONS
Permission is hereby granted, free of charge, to any person obtaining
a copy of the Font Software, to use, study, copy, merge, embed, modify,
redistribute, and sell modified and unmodified copies of the Font
Software, subject to the following conditions:

1) Neither the Font Software nor any of its individual components,
in Original or Modified Versions, may be sold by itself.

2) Original or Modified Versions of the Font Software may be bundled,
redistributed and/or sold with any software, provided that each copy
contains the above copyright notice and this license. These can be
included either as stand-alone text files, human-readable headers or
in the appropriate machine-readable metadata fields within text or
binary files as long as those fields can be easily viewed by the user.

3) No Modified Version of the Font Software may use the Reserved Font
Name(s) unless explicit written permission is granted by the corresponding
Copyright Holder. This restriction only applies to the primary font name as
presented to the users.

4) The name(s) of the Copyright Holder(s) or the Author(s) of the Font
Software shall not be used to promote, endorse or advertise any
Modified Version, except to acknowledge the contribution(s) of the
Copyright Holder(s) and the Author(s) or with their explicit written
permission.

5) The Font Software, modified or unmodified, in part or in whole,
must be distributed entirely under this license, and must not be
distributed under any other license. The requirement for fonts to
remain under this license does not apply to any document created
using the Font Software.

TERMINATION
This license becomes null and void if any of the above conditions are
not met.

DISCLAIMER
THE FONT SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND,
EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO ANY WARRANTIES OF
MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT
OF COPYRIGHT, PATENT, TRADEMARK, OR OTHER RIGHT. IN NO EVENT SHALL THE
COPYRIGHT HOLDER BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY,
INCLUDING ANY GENERAL, SPECIAL, INDIRECT, INCIDENTAL, OR CONSEQUENTIAL
DAMAGES, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING
FROM, OUT OF THE USE OR INABILITY TO USE THE FONT SOFTWARE OR FROM
OTHER DEALINGS IN THE FONT SOFTWARE.
```

### Lucide

The icons drawn by the interface, from the npm package `@lucide/svelte`.

```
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
```

These of its icons come from the Feather project, Copyright (c) 2013-present Cole Bemis, under the MIT licence printed above:

```
airplay, alert-circle, alert-octagon, alert-triangle, aperture, arrow-down-circle, arrow-down-left,
arrow-down-right, arrow-down, arrow-left-circle, arrow-left, arrow-right-circle, arrow-right,
arrow-up-circle, arrow-up-left, arrow-up-right, arrow-up, at-sign, calendar, cast, check,
chevron-down, chevron-left, chevron-right, chevron-up, chevrons-down, chevrons-left, chevrons-right,
chevrons-up, circle, clipboard, clock, code, columns, command, compass, corner-down-left,
corner-down-right, corner-left-down, corner-left-up, corner-right-down, corner-right-up,
corner-up-left, corner-up-right, crosshair, database, divide-circle, divide-square, dollar-sign,
download, external-link, feather, frown, hash, headphones, help-circle, info, italic, key, layout,
life-buoy, link-2, link, loader, lock, log-in, log-out, maximize, meh, minimize, minimize-2,
minus-circle, minus-square, minus, monitor, moon, more-horizontal, more-vertical, move, music,
navigation-2, navigation, octagon, pause-circle, percent, plus-circle, plus-square, plus, power,
radio, rss, search, server, share, shopping-bag, sidebar, smartphone, smile, square, table-2,
tablet, target, terminal, trash-2, trash, triangle, tv, type, upload, x-circle, x-octagon, x-square,
x, zoom-in, zoom-out
```

The logo and the icons of the app itself (`public/`, `packaging/icons` and the drawables in `packaging/android`) are LowMail's own.

## Libraries

LowMail is built with libraries that are not copied into this repository. They are named, with their versions, in:

- `go.mod` for both programs. `go list -deps -f '{{with .Module}}{{.Path}} {{.Dir}}{{end}}' . ./cmd/lowmail | sort -u` prints the modules built into them on this system, with the folder of each, where its licence file is. Go's standard library is part of them too; its licence is `LICENSE` in the folder `go env GOROOT` prints.
- `package.json` for the interface, with the exact versions in `bun.lock`. After `bun install`, the licence of each package is in its folder under `node_modules`. `@wailsio/runtime` comes without the file: it is part of Wails, under the MIT licence printed above, Copyright (c) 2018-Present Lea Anthony.
- `packaging/android/app/build.gradle` for the Android app: the AndroidX libraries, under the Apache License 2.0.

Each release also has a software bill of materials, `LowMail-<version>-sbom.spdx.json`. The AppImage carries, besides LowMail, the system libraries it needs, among them GTK and WebKitGTK, as Ubuntu 22.04 distributes them and under their own licences.
