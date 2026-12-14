# Changelog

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
