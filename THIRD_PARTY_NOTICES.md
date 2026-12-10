# Third-party notices

This repository is licensed under the MIT License (see [LICENSE](LICENSE)). It
depends on the Go modules below, pinned by `go.mod` and `go.sum`. Each module's
license text ships with the module itself; this file records the attribution.

| Module | Version | License | Copyright |
| --- | --- | --- | --- |
| github.com/dop251/goja | v0.0.0-20261203221755-2444fb574d84 | MIT | Copyright (c) 2016 Dmitry Panov; Copyright (c) 2012 Robert Krimen |
| github.com/wisdomLei/relaybot/sdk | v0.1.1 | MIT | Copyright (c) 2026 RelayBot contributors |
| golang.org/x/crypto | v0.58.0 | BSD-3-Clause | Copyright 2009 The Go Authors |
| golang.org/x/sys | v0.49.0 | BSD-3-Clause | Copyright 2009 The Go Authors |
| modernc.org/sqlite | v1.62.0 | BSD-3-Clause | Copyright (c) 2017 The Sqlite Authors |
| github.com/dlclark/regexp2/v2 | v2.11.0 | MIT | Copyright (c) Doug Clark |
| github.com/dustin/go-humanize | v1.1.0 | MIT | Copyright (c) 2005-2008 Dustin Sallings |
| github.com/go-sourcemap/sourcemap | v2.1.3+incompatible | BSD-3-Clause | Copyright (c) 2016 The github.com/go-sourcemap/sourcemap Contributors |
| github.com/google/pprof | v0.0.0-20261016150608-1facf8f91b50 | Apache-2.0 | Copyright The Go Authors |
| github.com/google/uuid | v1.6.0 | BSD-3-Clause | Copyright (c) 2009,2014 Google Inc. |
| github.com/mattn/go-isatty | v0.0.24 | MIT | Copyright (c) Yasuhiro MATSUMOTO |
| github.com/ncruces/go-strftime | v1.1.0 | MIT | Copyright (c) 2022 Nuno Cruces |
| github.com/remyoudompheng/bigfft | v0.0.0-20230129092748-24d4a6f8daec | BSD-3-Clause | Copyright (c) 2012 The Go Authors |
| golang.org/x/text | v0.43.0 | BSD-3-Clause | Copyright 2009 The Go Authors |
| modernc.org/libc | v1.80.1 | BSD-3-Clause | Copyright (c) 2017 The Libc Authors |
| modernc.org/mathutil | v1.7.1 | BSD-3-Clause | Copyright (c) 2014 The mathutil Authors |
| modernc.org/memory | v1.12.1 | BSD-3-Clause | Copyright (c) 2017 The Memory Authors |

The indirect modules are pulled in by the script runtime (goja), the pure-Go
SQLite driver (modernc.org/sqlite) and the Go standard-library build
dependencies they use.

If this repository ever distributes compiled binaries that embed these modules,
the corresponding license texts (including the Apache License 2.0 for pprof)
must be included with the distribution. Source distributions can rely on the
module proxy and the pinned checksums in `go.sum`.
