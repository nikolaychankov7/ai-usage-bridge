# AIUsageBridge

### See how much AI quota you have left, right in your menu bar

**Codex** · **Claude** · **Antigravity** — right next to the clock.

![AIUsageBridge preview](docs/preview.svg)

*Illustration with example numbers.*

---

## ✨ What you get

- **Three providers, one glance.** The menu bar shows the 5-hour and weekly
  window for each provider side by side: `GPT`, `CL`, `AG`.
- **Color that reads instantly.** Healthy quota is colored per provider,
  anything below 20% turns red, stale or missing readings go gray.
- **A proper popover.** Click the label to see cards with progress bars, reset
  times, live countdowns and the last time each provider was checked.
- **See when a reading is old.** Grayed-out values show the last known quota and
  when it was checked.
- **Pay-per-use accounts too.** With an API key or cloud account there is no quota
  to count down, so the popover shows **Pay per use · no limits**.

```
GPT 98% · 3%  |  CL 14% · 37%  |  AG 55% · 19%
```

First number: 5-hour window. Second number: weekly window.

---

## 🚀 Install

Requires **macOS 13 or later** (Intel or Apple Silicon) and at least one
installed, signed-in provider CLI (`codex`, `claude`, or `agy`).

Run this in Terminal:

```sh
curl -fsSL https://github.com/nikolaychankov7/ai-usage-bridge/releases/latest/download/install.sh | sh
```

It verifies the download, installs into **Applications** and offers to start the
app now and at every login. Look for `GPT`, `CL`, or `AG` in your menu bar; only
connected providers appear. No Go, Xcode, or source checkout needed.

To update, run the same command with `update.sh`:

```sh
curl -fsSL https://github.com/nikolaychankov7/ai-usage-bridge/releases/latest/download/update.sh | sh
```

### Prefer the browser?

Download `AIUsageBridge-macos-universal.zip` from
[GitHub Releases](https://github.com/nikolaychankov7/ai-usage-bridge/releases),
then either run `sh install.sh --archive AIUsageBridge-macos-universal.zip` with
the release's `install.sh`, or unzip it, move **AIUsageBridge.app** to
**Applications** and open it.

> The app is ad-hoc signed and hasn't been notarized by Apple, so macOS blocks a
> copy you unzip yourself. If you trust the release, choose **Open Anyway** in
> **System Settings → Privacy & Security**. Until then macOS keeps the app and
> its quota helper suspended, so no quota appears even when your CLIs are
> signed in.

See the [menu bar guide](docs/menubar.md#install-and-build) for details and
troubleshooting. If the menu bar shows `AI —`, open the popover to check whether
a CLI is unavailable, signed out, or unable to report quota.

### Uninstall

Quit AIUsageBridge. If your [release](https://github.com/nikolaychankov7/ai-usage-bridge/releases)
lists `uninstall.sh` under **Assets**, download it and run `sh uninstall.sh`
from the download folder. For releases without that asset, see the
[uninstall guide](docs/menubar.md#uninstall).

---

## 🎨 What the colors mean

| Look | Meaning |
| -- | -- |
| 🟢 Green | Codex at 20% or above |
| 🟠 Orange | Claude at 20% or above |
| 🔵 Blue | Antigravity at 20% or above |
| 🔴 Red | Remaining quota is below 20% |
| ⚪ Gray | Stale, unavailable, or missing reading |

Each window stays current only until its source deadline or its reset time,
whichever comes first. After that the last known value is shown in gray with
the time it was last checked.

---

## 🔒 Privacy

AIUsageBridge uses the sign-ins you already have in your provider CLIs. It
doesn't copy or store your tokens. The app keeps quota readings and timestamps
locally, without account details or raw provider output.

---

## 📚 Learn more

- [Menu bar guide](docs/menubar.md)
- [Build, testing, and provider details](AGENTS.md)

## 💬 Feedback and support

Found a bug or have an idea? [Open an issue](https://github.com/nikolaychankov7/ai-usage-bridge/issues).
Pull requests are limited to collaborators. If the app helps you, you can
support it with the **Sponsor** button.

## License

MIT — see [LICENSE](LICENSE).
