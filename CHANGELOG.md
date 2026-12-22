# Changelog

## [0.13.0](https://github.com/parallelworks/piko/compare/v0.12.1...v0.13.0) (2026-12-22)


### Features

* **cli:** releases include prebuilt binaries for macOS, Linux and Windows ([#141](https://github.com/parallelworks/piko/issues/141)) ([35977ab](https://github.com/parallelworks/piko/commit/35977ab2103d241cc2e76784ef7740e9d35e0a70))
* **daemon:** open any file a session's replies link to ([#142](https://github.com/parallelworks/piko/issues/142)) ([60a0d8d](https://github.com/parallelworks/piko/commit/60a0d8d3820c1b4f9886aeb03ad9d8584a8ef6fb))
* inline argument completion for slash commands ([#145](https://github.com/parallelworks/piko/issues/145)) ([dafd69e](https://github.com/parallelworks/piko/commit/dafd69e3a503c68f930f8966b1c108e0ad04530a))

## [0.12.1](https://github.com/parallelworks/piko/compare/v0.12.0...v0.12.1) (2026-12-21)


### Bug Fixes

* **daemon:** sessions no longer fail every git, gh and ssh command after the macOS login session the daemon started in ends ([#124](https://github.com/parallelworks/piko/issues/124)) ([fac8b75](https://github.com/parallelworks/piko/commit/fac8b75a968f92eea1df8598f7c7479ab03e6f50))
* values the Bash tool's env gives are checked like the same values written in the command ([#126](https://github.com/parallelworks/piko/issues/126)) ([71c7c3c](https://github.com/parallelworks/piko/commit/71c7c3ccda3a6653b146f3f5c2ea58bf3a7255eb))

## [0.12.0](https://github.com/parallelworks/piko/compare/v0.11.0...v0.12.0) (2026-12-20)


### ⚠ BREAKING CHANGES

* internalize the terminal UI and agents command packages ([#114](https://github.com/parallelworks/piko/issues/114))

### Bug Fixes

* **conpty:** closing a pseudo console no longer hangs when nothing reads its output ([#117](https://github.com/parallelworks/piko/issues/117)) ([0d5604a](https://github.com/parallelworks/piko/commit/0d5604a5a9669dac3d15fddcbc7e1b4dad1ede83))


### Performance Improvements

* **client:** a subagent opened by its link appears sooner on a slow connection ([#110](https://github.com/parallelworks/piko/issues/110)) ([78ed86b](https://github.com/parallelworks/piko/commit/78ed86b82c1c2c5837e8b3f9d666f5c0d8b68cbc))
* **client:** switching between sessions on one computer no longer redraws its header and session list ([#111](https://github.com/parallelworks/piko/issues/111)) ([b8c3ccb](https://github.com/parallelworks/piko/commit/b8c3ccb6db7c44f92fb8ec8326615014a0ed43a6))


### Code Refactoring

* internalize the terminal UI and agents command packages ([#114](https://github.com/parallelworks/piko/issues/114)) ([19283b7](https://github.com/parallelworks/piko/commit/19283b7796dd9dba1c80fa212fcbc66deb9c7597))

## [0.11.0](https://github.com/parallelworks/piko/compare/v0.10.0...v0.11.0) (2026-12-18)


### ⚠ BREAKING CHANGES

* internalize the registry broker ([#91](https://github.com/parallelworks/piko/issues/91))
* **client:** branch buttons and the branched prompt come from the package ([#97](https://github.com/parallelworks/piko/issues/97))
* internalize provider, MCP, hook, permission and text packages ([#100](https://github.com/parallelworks/piko/issues/100))

### Features

* **daemon:** workspace file previews from session workspaces ([#83](https://github.com/parallelworks/piko/issues/83)) ([03b7b7d](https://github.com/parallelworks/piko/commit/03b7b7d98bb5b27fdef826de7af4cf7596f4b95d))
* **preview:** the mobile app speaks the reader's language when you long-press a message, reopen a session or start a sandbox ([#56](https://github.com/parallelworks/piko/issues/56)) ([e015951](https://github.com/parallelworks/piko/commit/e015951c330300674644d2b286360d0148e77197))


### Bug Fixes

* **client:** a starting, stopped or failed sandbox lists each of its sessions twice ([#106](https://github.com/parallelworks/piko/issues/106)) ([1b88f2e](https://github.com/parallelworks/piko/commit/1b88f2e6e2b1fb7681549ee3cc047f05826a7e59))
* **client:** the Claude Code accounts panel lists a signed-out default account only while it is the selected one ([#99](https://github.com/parallelworks/piko/issues/99)) ([318cc69](https://github.com/parallelworks/piko/commit/318cc69794156753af9accc6c1ac34ab443137e7))
* **daemon:** a session with a command still running in the background shows as idle ([#105](https://github.com/parallelworks/piko/issues/105)) ([a2bed89](https://github.com/parallelworks/piko/commit/a2bed8903952ba60467b110d6340f130a9509073))
* no prompt is pinned while scrolling up through work that continued after a turn ended ([#108](https://github.com/parallelworks/piko/issues/108)) ([c2e4572](https://github.com/parallelworks/piko/commit/c2e45721c29b9fc6058b3ba359e993d0bce9b6ac))
* **preview:** a conversation's rows keep their place when it is read again ([#60](https://github.com/parallelworks/piko/issues/60)) ([871c107](https://github.com/parallelworks/piko/commit/871c1075f1eef5fa36b0d27a6ee473fabb098eb9))
* scrolling up a session stops loading earlier messages without saying why ([#109](https://github.com/parallelworks/piko/issues/109)) ([c157ac6](https://github.com/parallelworks/piko/commit/c157ac6abec5ee9dae4d3a2994be35916b77cfb8))
* **server:** a session's teardown waits for its Claude metadata query ([#103](https://github.com/parallelworks/piko/issues/103)) ([542c9d4](https://github.com/parallelworks/piko/commit/542c9d49fc2da693f3c03226a06a3020480aefdf))


### Code Refactoring

* **client:** branch buttons and the branched prompt come from the package ([#97](https://github.com/parallelworks/piko/issues/97)) ([5720bc3](https://github.com/parallelworks/piko/commit/5720bc38426e5794e557f3b27d604951e3d491cb))
* internalize provider, MCP, hook, permission and text packages ([#100](https://github.com/parallelworks/piko/issues/100)) ([3f7df06](https://github.com/parallelworks/piko/commit/3f7df06e5cffd70ee9848a03c0cc3c000d778d38))
* internalize the registry broker ([#91](https://github.com/parallelworks/piko/issues/91)) ([74f9e1b](https://github.com/parallelworks/piko/commit/74f9e1b5ab03f345bb7a0a48ce996136e4cd541e))

## [0.10.0](https://github.com/parallelworks/piko/compare/v0.9.1...v0.10.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **client:** each panel's calls load with the panel, not on every page ([#49](https://github.com/parallelworks/piko/issues/49))
* internalize CLI formatting helpers ([#80](https://github.com/parallelworks/piko/issues/80))
* internalize pod initialization ([#82](https://github.com/parallelworks/piko/issues/82))
* internalize bundled skills ([#81](https://github.com/parallelworks/piko/issues/81))
* internalize config path and JSON helpers ([#79](https://github.com/parallelworks/piko/issues/79))
* move Piko implementation behind the embedding API ([#77](https://github.com/parallelworks/piko/issues/77))

### Features

* **chrome:** let piko use your Chrome in tab groups you can see and stop ([#29](https://github.com/parallelworks/piko/issues/29)) ([a5c1190](https://github.com/parallelworks/piko/commit/a5c11906e0d8206763071ee43529dff2c3e246fe))
* **client:** keep image previews and upload progress through Send ([#76](https://github.com/parallelworks/piko/issues/76)) ([bb8685a](https://github.com/parallelworks/piko/commit/bb8685ac113f2d624d2d353f8ad2f4e73b231c15))
* context usage in live session state, with a gauge for web clients ([#85](https://github.com/parallelworks/piko/issues/85)) ([fd5e991](https://github.com/parallelworks/piko/commit/fd5e991ccebfa4ef880ef8ba60bca40e31d15643))
* inspect session hooks by event with /hooks ([#11](https://github.com/parallelworks/piko/issues/11)) ([3dc1ce2](https://github.com/parallelworks/piko/commit/3dc1ce2050350f1b532a8e35924457ba7a32f44a))
* inspect session status, cost and provider limits with /status, /cost and /usage ([#12](https://github.com/parallelworks/piko/issues/12)) ([8f83a7d](https://github.com/parallelworks/piko/commit/8f83a7d52d6a6850f03564b0a8f4bb3804652a76))
* **preview:** ! commands from the web run only on computers that allow them under /settings ([#62](https://github.com/parallelworks/piko/issues/62)) ([3f39a1b](https://github.com/parallelworks/piko/commit/3f39a1b8a1f0b1f1857e43034b14cef59fd3d00c))
* **preview:** a session's delete and leave confirms name removing its worktree in every language ([#57](https://github.com/parallelworks/piko/issues/57)) ([6b65f60](https://github.com/parallelworks/piko/commit/6b65f6072d1bfd8621e37dd29316ce2133784275))
* **preview:** words for the controls a host draws itself, such as Copy and Select text, in every language ([#55](https://github.com/parallelworks/piko/issues/55)) ([4cf5766](https://github.com/parallelworks/piko/commit/4cf5766056d2321de2dc1649606a139ead2ae14f))
* undo rewinds, switch saved timelines and branch a session ([#61](https://github.com/parallelworks/piko/issues/61)) ([0083bf8](https://github.com/parallelworks/piko/commit/0083bf86b9b3ea0c72d5b152e7e80922d4c4d960))


### Bug Fixes

* **client:** Escape does not recall the first unread prompt ([#53](https://github.com/parallelworks/piko/issues/53)) ([6f2235d](https://github.com/parallelworks/piko/commit/6f2235d4accfa7f3ac0c26c4398954b7ccbf7925))
* hosts whose API takes plan as a session's permission mode fail to type-check against the client ([#51](https://github.com/parallelworks/piko/issues/51)) ([d4d2ba6](https://github.com/parallelworks/piko/commit/d4d2ba6b4528cc23552b4d61910988025ab469d6))
* **preview:** a session switched to your own provider's model announces an allocation it doesn't bill ([#58](https://github.com/parallelworks/piko/issues/58)) ([edf5971](https://github.com/parallelworks/piko/commit/edf5971564d0cd49af73e8d06ff51e686c3a6d99))
* **tui:** colors don't follow a terminal theme switch ([#59](https://github.com/parallelworks/piko/issues/59)) ([9e90b80](https://github.com/parallelworks/piko/commit/9e90b809233a5df976a766d8a4ac5e6a49ac1c98))


### Performance Improvements

* **client:** each panel's calls load with the panel, not on every page ([#49](https://github.com/parallelworks/piko/issues/49)) ([0de927c](https://github.com/parallelworks/piko/commit/0de927cfc16855d947aabbd3855fbd9a95b178dd))


### Code Refactoring

* internalize bundled skills ([#81](https://github.com/parallelworks/piko/issues/81)) ([f7feaf3](https://github.com/parallelworks/piko/commit/f7feaf36f0ba850f0b44797c86569140eb6e1d01))
* internalize CLI formatting helpers ([#80](https://github.com/parallelworks/piko/issues/80)) ([b4d780a](https://github.com/parallelworks/piko/commit/b4d780afff66ca0039218f025f07e2417343833c))
* internalize config path and JSON helpers ([#79](https://github.com/parallelworks/piko/issues/79)) ([d65dbde](https://github.com/parallelworks/piko/commit/d65dbde0b55145736af763a977a203dd5c5c358c))
* internalize pod initialization ([#82](https://github.com/parallelworks/piko/issues/82)) ([d6a05f8](https://github.com/parallelworks/piko/commit/d6a05f8c0d05af6d3e5b949af7b328c68ec4e3c8))
* move Piko implementation behind the embedding API ([#77](https://github.com/parallelworks/piko/issues/77)) ([c24d45a](https://github.com/parallelworks/piko/commit/c24d45a23e54ebf528ea9a2caf9cc3551234ebf7))

## [0.9.1](https://github.com/parallelworks/piko/compare/v0.9.0...v0.9.1) (2026-12-14)


### Bug Fixes

* **client:** /add-dir loses recent directories when typing or clearing a search ([#38](https://github.com/parallelworks/piko/issues/38)) ([b9a62c9](https://github.com/parallelworks/piko/commit/b9a62c96ab6b74a508249fe42f14c81ed0f8afb1))
* **client:** sent prompts disappear or return as drafts after switching sessions ([#33](https://github.com/parallelworks/piko/issues/33)) ([8409531](https://github.com/parallelworks/piko/commit/8409531b803bc6df52381e24b13d672d68cf81d2))
* **daemon:** compacting a long session from the web can fail before its summary is ready ([#37](https://github.com/parallelworks/piko/issues/37)) ([440a4b0](https://github.com/parallelworks/piko/commit/440a4b0f8d7f195bf565c0e4d34322cc06d3c740))

## [0.9.0](https://github.com/parallelworks/piko/compare/v0.9.0-rc.0...v0.9.0) (2026-12-14)


### Features

* offer remote control for existing sessions in /rc setup ([#14](https://github.com/parallelworks/piko/issues/14)) ([516f995](https://github.com/parallelworks/piko/commit/516f995d1b936b9a5a11adf479fe0e02e4a2f8ab))
* review session rules and denied actions with /permissions and /approve ([#10](https://github.com/parallelworks/piko/issues/10)) ([d300976](https://github.com/parallelworks/piko/commit/d3009762161d3835191eec5b3414258b5a329c45))
* rewind remote sessions and work across multiple folders ([#32](https://github.com/parallelworks/piko/issues/32)) ([147bdcb](https://github.com/parallelworks/piko/commit/147bdcb62bd9fff88f89bd91cdb3341dfd5f2e6b))
* **tui:** get a link to continue the current session with /web ([#5](https://github.com/parallelworks/piko/issues/5)) ([fc3f440](https://github.com/parallelworks/piko/commit/fc3f440f6b420e7f2e0b5258426fb2c793e8eed0))


### Bug Fixes

* follow-up messages can jump ahead of queued commands ([#26](https://github.com/parallelworks/piko/issues/26)) ([5175eb0](https://github.com/parallelworks/piko/commit/5175eb06b028396b9ccd7c187fc6956ffdbccf37))
* the composer stops accepting input while sending a message ([#27](https://github.com/parallelworks/piko/issues/27)) ([695fe07](https://github.com/parallelworks/piko/commit/695fe07c8ad66e77249d01b0045dc51ff79b7f01))
