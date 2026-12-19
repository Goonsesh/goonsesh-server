# Goonsesh Server

Your own video library — on your own computer, shown by [goonsesh.com](https://goonsesh.com).

Goonsesh Server is a **fork of [Stash](https://github.com/stashapp/stash)**, the open-source library
app, made to work with goonsesh. Your videos, their file names and the library database stay on your
machine. You sign in with your goonsesh account once; after that goonsesh's own pages show your
library, read straight from this server by your browser.

- **The app:** one download — `Goonsesh-Server.dmg` (macOS), `Goonsesh-Server-Setup.exe` (Windows,
  installs for the user, no admin), a `.deb` (Ubuntu/Debian 22.04+/12+) — with the server and its
  web UI inside. Double-click: a small window asks you to sign in with goonsesh and pick your
  folders, or to bring your existing Stash library over. Afterwards it lives in the menu bar / tray
  and starts with your computer.
- **Headless:** `goonsesh-server --headless` runs the server alone (a NAS, a machine without a
  screen); setup is then done from another device's browser at `http://<server>:9977`. The app's
  own setup screen answers its own computer only. The Linux tarball is a server-only build
  (`-tags goonsesh_headless`: no window, no GTK) for any distro; both ship a systemd user unit.
- **Ports and data:** 9977 is the server (Stash's own UI is still there, for everything goonsesh's
  pages do not do yet). 9978 serves goonsesh's web app from this computer (`http://localhost:9978`),
  fetched from goonsesh.com; `GOONSESH_WEB_PORT=off` turns that off. Data lives in
  `~/Library/Application Support/Goonsesh Server` (macOS), `%AppData%\Goonsesh Server` (Windows),
  `~/.config/goonsesh-server` (Linux); `GOONSESH_DATA_DIR` overrides it.
- **Coming from Stash:** the setup finds a Stash in `~/.stash`, or you point it at the folder with
  Stash's `config.yml` (beside the program on Windows, a container's config folder). Its database
  is copied; pictures, covers and previews become Goonsesh Server's own files (hard links on the
  same drive, copies otherwise), so nothing done here changes or deletes anything of Stash's. Scan
  exclusions, metadata sources with their keys, installed scrapers and plugins and the sign-in come
  along. A library folder that has another name on this computer can be placed during setup.
  A Stash on a NAS or another computer is read by the address it is opened at (with its API key when
  it has a password): its database is copied over the network, then its covers and previews.
- **Set up again** (Settings, Library) answers the first question anew on a running server. The
  library until then is kept whole in `previous` in the data folder and can be chosen again. On a
  server without a window these controls are off; `GOONSESH_LAN_SETTINGS=1` opens them to everyone
  on the home network.
- **Metadata:** after each scan new videos are filled in from
  - metadata files beside them: a plain JSON file (see `internal/goonsesh/sidecar.go` for the
    fields), yt-dlp's `<video>.info.json`, a Kodi/Jellyfin `<video>.nfo` or `movie.nfo`;
  - the metadata databases you added on goonsesh's page for this computer — StashDB, ThePornDB,
    FansDB, PMVStash or any stash-box, with your own key, which stays in this server's config;
  - the performers, studios and tags the library already knows, found in the file's name.

  Each fills only what is empty and adds names; a video marked organized is left alone.
- **What goonsesh learns:** that this server exists, its name, version and the addresses your
  browser can reach it at (a heartbeat every minute). Not your files, their names or your library.
  When you connect the server, goonsesh asks whether it may recognise your videos ("Let goonsesh
  recognise your videos", on unless you say no; the same switch is on your computer's page on
  goonsesh afterwards). With it on, this server also sends fingerprints of your videos' frames and
  what you filled in about each video: its title, date, studio code, director and description, its
  performers, studio and categories, and its source links. goonsesh uses that to show a video's
  clips, to tell clips of that footage where they are from, and to offer somebody else's copy of
  the same footage what yours is filled in with — each fact as a suggestion they can take or leave.
  Never sent: pictures, file names or paths, your ratings, what you watched or when. With it off
  nothing is hashed or sent, and switching it off deletes what was sent.
- **Install from a terminal:** the packages are not signed with an Apple or Microsoft certificate,
  so a browser download is met with a warning. A download from the terminal is not:
  macOS `curl -fsSL https://goonsesh.com/server/install.sh | bash`, Windows (PowerShell)
  `irm https://goonsesh.com/server/install.ps1 | iex`. Both read the current version and its
  checksum from `https://goonsesh.com/goonsesh-server.json`, check the download and install it for
  the user; they are `scripts/goonsesh/install/` here. The app updates itself from the same file.
  The bundled ffmpeg and ffprobe are GPL builds; their sources are at ffmpeg.org.
- **Build:** Go 1.26 (`GOTOOLCHAIN=go1.26.9`), `make pre-ui ui`, `scripts/goonsesh/fetch-ffmpeg.sh
  windows|linux`, then `scripts/goonsesh/package-{macos,windows,linux}.sh` → `dist/<os>/`. Windows
  cross-compiles (`brew install mingw-w64`); Linux builds in an Ubuntu 22.04 container
  (Docker; on a Mac `colima start --vm-type vz --vz-rosetta`). `TARGET=preview` and `TARGET=sim`
  build against other goonsesh backends (`scripts/goonsesh/targets.sh`). The desktop app is
  `cmd/goonsesh` (Wails v3 window + tray, build tag `goonsesh_app`); `cmd/stash` is upstream's
  entry point, kept for merging.
- **What goonsesh adds:** `cmd/goonsesh` (the app), `internal/goonsesh/` (sign-in, Stash import,
  metadata files, setup screen, the web app's mirror) and `internal/api/goonsesh*.go` (the routes
  goonsesh's pages may call — an allowlist behind the owner's session token, never Stash's own
  API). Stash's core is changed in as few places as possible so upstream releases merge cleanly.

**License.** Like Stash, Goonsesh Server is free software under the
[GNU AGPL-3.0](LICENSE); the source of every release is published. The goonsesh name and logo are
trademarks of Goonsesh LLC and are not covered by that license. Everything below this line is Stash's
own README.

---

# Stash

[![Build](https://github.com/stashapp/stash/actions/workflows/build.yml/badge.svg?branch=develop&event=push)](https://github.com/stashapp/stash/actions/workflows/build.yml)
[![Docker pulls](https://img.shields.io/docker/pulls/stashapp/stash?logo=docker)](https://hub.docker.com/r/stashapp/stash 'DockerHub')
[![GitHub Sponsors](https://img.shields.io/github/sponsors/stashapp?logo=github)](https://github.com/sponsors/stashapp)
[![Open Collective backers](https://img.shields.io/opencollective/backers/stashapp?logo=opencollective)](https://opencollective.com/stashapp)
[![Go Report Card](https://goreportcard.com/badge/github.com/stashapp/stash)](https://goreportcard.com/report/github.com/stashapp/stash)
[![Discord](https://img.shields.io/discord/559159668438728723.svg?logo=discord)](https://discord.gg/2TsNFKt)
[![GitHub release (latest by date)](https://img.shields.io/github/v/release/stashapp/stash?logo=github)](https://github.com/stashapp/stash/releases/latest)
[![Codeberg Translate](https://img.shields.io/weblate/progress/stash?server=https%3A%2F%2Ftranslate.codeberg.org&logo=weblate)](https://translate.codeberg.org/engage/stash/)
[![GitHub issues by-label](https://img.shields.io/github/issues-raw/stashapp/stash/bounty?logo=github)](https://github.com/stashapp/stash/labels/bounty)

<h3>Stash is a self-hosted webapp written in Go which organizes and serves your diverse content collection, catering to both your SFW and NSFW needs.</h3>

![Screenshot of Stash web application interface](docs/readme_assets/demo_image.png)

- Stash gathers information about videos in your collection from the internet, and is extensible through the use of community-built plugins for a large number of content producers and sites.
- Stash supports a wide variety of both video and image formats.
- You can tag videos and find them later.
- Stash provides statistics about performers, tags, studios and more.

You can [watch a SFW demo video](https://vimeo.com/545323354) to see it in action.

For further information see [Support & Resources](#support--resources) section.

## Installing Stash

> [!tip]
Step-by-step instructions are available at [docs.stashapp.cc/installation](https://docs.stashapp.cc/installation/).

> [!important]
> **Windows Users**
>
> As of version 0.27.0, Stash no longer supports _Windows 7, 8, Server 2008 and Server 2012._  
> At least Windows 10 or Server 2016 is required.
>
> **macOS Users**
>
> As of version 0.29.0, Stash requires _macOS 11 Big Sur_ or later.  
> As of version 0.32.0, Stash requires _macOS 12 Monterey_ or later.  
> Older versions can still be run through Docker.

<img src="docs/readme_assets/windows_logo.svg" width="100%" height="75"> Windows | <img src="docs/readme_assets/mac_logo.svg" width="100%" height="75"> macOS | <img src="docs/readme_assets/linux_logo.svg" width="100%" height="75"> Linux | <img src="docs/readme_assets/docker_logo.svg" width="100%" height="75"> Docker
:---:|:---:|:---:|:---:
[Latest Release](https://github.com/stashapp/stash/releases/latest/download/stash-win.exe) <br /> <sup><sub>[Development Preview](https://github.com/stashapp/stash/releases/download/latest_develop/stash-win.exe)</sub></sup> | [Latest Release](https://github.com/stashapp/stash/releases/latest/download/Stash.app.zip) <br /> <sup><sub>[Development Preview](https://github.com/stashapp/stash/releases/download/latest_develop/Stash.app.zip)</sub></sup> | [Latest Release (amd64)](https://github.com/stashapp/stash/releases/latest/download/stash-linux) <br /> <sup><sub>[Development Preview (amd64)](https://github.com/stashapp/stash/releases/download/latest_develop/stash-linux)</sub></sup> <br /> [More Architectures...](https://github.com/stashapp/stash/releases/latest) | [Instructions](docker/production/README.md) <br /> <sup><sub>[Sample docker-compose.yml](docker/production/docker-compose.yml)</sub></sup>

Download links for other platforms and architectures are available on the [Releases](https://github.com/stashapp/stash/releases) page.

### First Run

#### Windows/macOS Users: Security Prompt

On Windows or macOS, running the app might present a security prompt since the application binary isn't yet signed. 

- On Windows, bypass this by clicking "more info" and then the "run anyway" button.
- On macOS, Control+Click the app, click "Open", and then "Open" again.

#### ffmpeg

Stash requires FFmpeg. If you don't have it installed, Stash will prompt you to download a copy during setup. It is recommended that Linux users install `ffmpeg` from their distro's package manager.

## Usage

### Quickstart Guide

Stash is a web-based application. Once the application is running, the interface is available (by default) from `http://localhost:9999`.

On first run, Stash will prompt you for some configuration options and media directories to index, called "Scanning" in Stash. After scanning, your media will be available for browsing, curating, editing, and tagging.

Stash can pull metadata (performers, tags, descriptions, studios, and more) directly from many sites through the use of [scrapers](https://github.com/stashapp/stash/blob/develop/ui/v2.5/src/docs/en/Manual/Scraping.md), which integrate directly into Stash. Identifying an entire collection will typically require a mix of multiple sources:
- The stashapp team maintains [StashDB](https://stashdb.org/), a crowd-sourced repository of scene, studio, and performer information. Connecting it to Stash will allow you to automatically identify much of a typical media collection. It runs on our stash-box software and is primarily focused on mainstream digital scenes and studios. Instructions, invite codes, and more can be found in this guide to [Accessing StashDB](https://guidelines.stashdb.org/docs/faq_getting-started/stashdb/accessing-stashdb/).
- Several community-managed stash-box databases can also be connected to Stash in a similar manner. Each one serves a slightly different niche and follows their own methodology. A rundown of each stash-box, their differences, and the information you need to sign up can be found in the [Metadata Sources](https://docs.stashapp.cc/metadata-sources/stash-box-instances/) section of the documentation.
- Many community-maintained scrapers can also be downloaded, installed, and updated from within Stash, allowing you to pull data from a wide range of other websites and databases. They can be found by navigating to `Settings → Metadata Providers → Available Scrapers → Community (stable)`. These can be trickier to use than a stash-box because every scraper works a little differently. For more information, please visit the [CommunityScrapers repository](https://github.com/stashapp/CommunityScrapers).
- All of the above methods of scraping data into Stash are also covered in more detail in our [Guide to Scraping](https://docs.stashapp.cc/beginner-guides/guide-to-scraping/).

<sub>[StashDB](http://stashdb.org) is the canonical instance of our open source metadata API, [stash-box](https://github.com/stashapp/stash-box).</sub>

## Support & Resources

Need help or want to get involved? Start with the documentation, then reach out to the community if you need further assistance.

### Documentation

- [Official documentation](https://docs.stashapp.cc) - official guides guides and troubleshooting.
- [In-app manual](https://docs.stashapp.cc/in-app-manual) press <kbd>Shift</kbd> + <kbd>?</kbd> in the app or view the manual online.
- [FAQ](https://discourse.stashapp.cc/c/support/faq/28) - common questions and answers.
- [Community wiki](https://discourse.stashapp.cc/tags/c/community-wiki/22/stash) - guides, how-to’s and tips.
  
### Community & Discussion

- [Community forum](https://discourse.stashapp.cc) - community support, feature requests and discussions.
- [Discord](https://discord.gg/2TsNFKt) - real-time chat and community support.
- [GitHub discussions](https://github.com/stashapp/stash/discussions) - community support and feature discussions.
- [Lemmy community](https://discuss.online/c/stashapp) - board-style community space.

### Community Scrapers & Plugins

- [Metadata sources](https://docs.stashapp.cc/metadata-sources/)
- [Plugins](https://docs.stashapp.cc/plugins/)
- [Themes](https://docs.stashapp.cc/themes/)
- [Other projects](https://docs.stashapp.cc/other-projects/)

## Architecture

You can find an overview of Stash's architecture in the [ARCHITECTURE.md](docs/ARCHITECTURE.md) document.

## Contributing

We welcome contributions and help from all humans who want to improve the project.

Before contributing, please read the [Contributing](docs/CONTRIBUTING.md) document to understand our guidelines and processes for contributing to the project.

You can learn about setting up a local development environment in the [Development](docs/DEVELOPMENT.md) document. 

## Translation

The widget below shows the current translation status of Stash across all supported languages. If you want to help us translate Stash, you can make an account at [Codeberg Translate](https://translate.codeberg.org/projects/stash/stash/) to contribute to new or existing languages. Thanks!

[![Translation status](https://translate.codeberg.org/widget/stash/stash/multi-auto.svg)](https://translate.codeberg.org/engage/stash/)