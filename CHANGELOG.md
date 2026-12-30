# Changelog

## [0.18.4](https://github.com/parallelworks/piko/compare/v0.18.3...v0.18.4) (2026-12-30)


### Bug Fixes

* a Claude or Antigravity sign-in can be refused its terminal ([#297](https://github.com/parallelworks/piko/issues/297)) ([1c6678a](https://github.com/parallelworks/piko/commit/1c6678a9a23ca4f7c5b0ae87951c5e5fe0c352a4))
* a notice or command output filed as /clear runs can turn up in the next session ([#299](https://github.com/parallelworks/piko/issues/299)) ([2f25f55](https://github.com/parallelworks/piko/commit/2f25f55459ab02984ae32c237a1cc4d139862620))
* a repository or git folder whose name ends in a space isn't read as git reads it ([#300](https://github.com/parallelworks/piko/issues/300)) ([b690b66](https://github.com/parallelworks/piko/commit/b690b660d34757816f3309ff39540c4195ee3cf5))
* a rewound message whose text opens a command keeps the files it attached ([#295](https://github.com/parallelworks/piko/issues/295)) ([3971255](https://github.com/parallelworks/piko/commit/3971255ee8041ecc9d96c083d177ce40106ca591))
* a settings file that can't be read for a moment takes its deny rules and the workspace's approval with it ([#298](https://github.com/parallelworks/piko/issues/298)) ([f504de9](https://github.com/parallelworks/piko/commit/f504de9a3050b444dc87ca3090a63379f3085886))
* a tool call can run after the turn is stopped while a hook still judges it ([#293](https://github.com/parallelworks/piko/issues/293)) ([f8846ff](https://github.com/parallelworks/piko/commit/f8846ff046885ff8b2392f35d9080248aa849288))
* the sandbox can leave a linked worktree's .git writable when the repository's path has a [ or \ ([#294](https://github.com/parallelworks/piko/issues/294)) ([676581c](https://github.com/parallelworks/piko/commit/676581c8aa96c00a574cca3102e1293ad34115a6))

## [0.18.3](https://github.com/parallelworks/piko/compare/v0.18.2...v0.18.3) (2026-12-30)


### Bug Fixes

* a session shows as inactive while its background commands still run ([#289](https://github.com/parallelworks/piko/issues/289)) ([a9dda77](https://github.com/parallelworks/piko/commit/a9dda7783568cfc9acb2b3e0b4f7d6804db3758f))
* leaving plan mode during /compact, /clear or a rewind can leave the model told to plan ([#290](https://github.com/parallelworks/piko/issues/290)) ([0b5ae42](https://github.com/parallelworks/piko/commit/0b5ae42c1a92431dbc7f8a9400f54f9ec3b0ae67))

## [0.18.2](https://github.com/parallelworks/piko/compare/v0.18.1...v0.18.2) (2026-12-30)


### Bug Fixes

* /hooks shows a denial's reason twice, and the approval dialog can leave out why a hook asks ([#262](https://github.com/parallelworks/piko/issues/262)) ([6e058c0](https://github.com/parallelworks/piko/commit/6e058c0e21ddb40c7a2e87ea7209c44f72f92f1d))
* a call one hook allows and another stops is refused with the allow's reason ([#260](https://github.com/parallelworks/piko/issues/260)) ([52bbdd5](https://github.com/parallelworks/piko/commit/52bbdd5db39344d04c2ea993f66c5893aeaa1c1d))
* a daemon can leave its socket file behind, or remove that of a running daemon ([#279](https://github.com/parallelworks/piko/issues/279)) ([4c61914](https://github.com/parallelworks/piko/commit/4c61914d5a2168472b8f8fd99cd24956b024ecd2))
* a message Antigravity already answered can be sent to it twice ([#282](https://github.com/parallelworks/piko/issues/282)) ([fbc9576](https://github.com/parallelworks/piko/commit/fbc957621172cddca58d34223b4c25d6d140721d))
* a message sent again after an interrupt can wait twice for a stalled Claude Code ([#241](https://github.com/parallelworks/piko/issues/241)) ([c840deb](https://github.com/parallelworks/piko/commit/c840deb9bb30e18ea0fae768b11a45e362f8203e))
* a message sent right after you sign in to Claude Code is treated as signed out ([#229](https://github.com/parallelworks/piko/issues/229)) ([3898e3b](https://github.com/parallelworks/piko/commit/3898e3b0feca80221eb0459510e085f6f7861083))
* a message sent while Antigravity works can leave the turn running, hide its error or go out twice ([#273](https://github.com/parallelworks/piko/issues/273)) ([34da750](https://github.com/parallelworks/piko/commit/34da750de4c33f58952dfb90f23f8f115df29780))
* a queued or resent message can run a skill's shell commands for a remote sender ([#232](https://github.com/parallelworks/piko/issues/232)) ([9647cfc](https://github.com/parallelworks/piko/commit/9647cfc5ed16b42dea13e7c48973ce52fce44ef3))
* a self-paced loop started at the host keeps the host's permissions after someone on the web changes its prompt ([#228](https://github.com/parallelworks/piko/issues/228)) ([24134d5](https://github.com/parallelworks/piko/commit/24134d58f9fdc8c78a2416c80262b9b1337c2ec6))
* a session another account left unfinished can go on with this computer's sign-in ([#286](https://github.com/parallelworks/piko/issues/286)) ([92941c6](https://github.com/parallelworks/piko/commit/92941c63adf9dcb721b8edace8a71534c177da54))
* a session on another machine says EOF, not why the connection to it ended ([#281](https://github.com/parallelworks/piko/issues/281)) ([132f518](https://github.com/parallelworks/piko/commit/132f51856384858aec15feac10267ca355c8913b))
* a shell placeholder in a scheduled skill's arguments runs each time the schedule fires ([#247](https://github.com/parallelworks/piko/issues/247)) ([bcb00b0](https://github.com/parallelworks/piko/commit/bcb00b042a0b06670d8a3a764dc3b47613a91ce6))
* a skill or command sent from the web starts when its arguments complete a shell placeholder ([#225](https://github.com/parallelworks/piko/issues/225)) ([7f5edfb](https://github.com/parallelworks/piko/commit/7f5edfb973f8ee71db210a468b271bb2544f86aa))
* a stalled Claude Code can hold up model lists for minutes ([#231](https://github.com/parallelworks/piko/issues/231)) ([f918a2e](https://github.com/parallelworks/piko/commit/f918a2e888e646aec8782da3cfe1efa6f6360bd6))
* an answer from the daemon running a session can be lost on the way through another daemon ([#268](https://github.com/parallelworks/piko/issues/268)) ([d21fedf](https://github.com/parallelworks/piko/commit/d21fedfa010ce3e2cf34c62d4c1d1867050274b9))
* an image dropped into a session on another machine can stay out of the message after a failed upload ([#270](https://github.com/parallelworks/piko/issues/270)) ([3211ed6](https://github.com/parallelworks/piko/commit/3211ed6bc3c88960abcd97d1b72f15ac626b1b26))
* Claude Code adds files to a prompt on its own, ignoring piko's rules for reading them ([#243](https://github.com/parallelworks/piko/issues/243)) ([d3fedd7](https://github.com/parallelworks/piko/commit/d3fedd7a810a2611043b79b41b9f8bd2be3afd56))
* **client:** a message already sent comes back to the composer when the computer is slow to answer ([#287](https://github.com/parallelworks/piko/issues/287)) ([5e7a4b3](https://github.com/parallelworks/piko/commit/5e7a4b3de1d07e13ba69c4e3bc46b1430204969e))
* files a prompt names are attached even when a deny rule covers them ([#250](https://github.com/parallelworks/piko/issues/250)) ([4b3d7fd](https://github.com/parallelworks/piko/commit/4b3d7fd65840b9fb82be80de6242deeb2314b93f))
* going on with an Antigravity session can hide a missing sign-in, stop the next turn or drop an image the model took ([#283](https://github.com/parallelworks/piko/issues/283)) ([86d38d9](https://github.com/parallelworks/piko/commit/86d38d990cbe0c9de725dbb01808d1efea31e16c))
* on a slow computer, piko can leave an Antigravity sign-in behind in a session folder no agy uses ([#258](https://github.com/parallelworks/piko/issues/258)) ([425039e](https://github.com/parallelworks/piko/commit/425039e4892dbeff9e2ef2501b51af3df98f217d))
* piko attaches files that pasted text happens to name ([#238](https://github.com/parallelworks/piko/issues/238)) ([ffe3114](https://github.com/parallelworks/piko/commit/ffe31146f4535d6f5507bc15351d9299a579ab44))
* piko can still treat a Claude Code account as signed out after you sign in ([#233](https://github.com/parallelworks/piko/issues/233)) ([86dfbe5](https://github.com/parallelworks/piko/commit/86dfbe58d10ca5a11280599263cee6628bb95bb4))
* reading a named pipe holds up a turn, and stopping the turn doesn't end it ([#269](https://github.com/parallelworks/piko/issues/269)) ([ececcfc](https://github.com/parallelworks/piko/commit/ececcfc4951d4d62d9c6d97b6de058eac4b9e9a9))
* rewinding to a message with a paste loses the paste or brings it back as typed text ([#235](https://github.com/parallelworks/piko/issues/235)) ([a15f1e4](https://github.com/parallelworks/piko/commit/a15f1e4b6a5057e1173c31851a523d3370e2a4dd))
* sending a rewound message again attaches files that only its pasted text names ([#255](https://github.com/parallelworks/piko/issues/255)) ([3cc3c65](https://github.com/parallelworks/piko/commit/3cc3c65f80e2f34306520bc8a67f933bcdf39b62))
* text pasted into a skill that runs as a subagent is read as shell placeholders ([#230](https://github.com/parallelworks/piko/issues/230)) ([e8ca51b](https://github.com/parallelworks/piko/commit/e8ca51b03ceafb29d54c3c23d4370674b143da94))
* text the user didn't type can run as a command when it is sent again after a rewind ([#239](https://github.com/parallelworks/piko/issues/239)) ([c672f31](https://github.com/parallelworks/piko/commit/c672f31e707a038c897427b6e7e88a7d9f39b2cc))
* the up arrow can bring back a command nobody typed after a session is resumed ([#244](https://github.com/parallelworks/piko/issues/244)) ([7a3f7fe](https://github.com/parallelworks/piko/commit/7a3f7fe460417d4a51819b4361334add4d8616fa))
* typing ! in front of a draft with a dropped image runs the command without the image's path ([#285](https://github.com/parallelworks/piko/issues/285)) ([3e51582](https://github.com/parallelworks/piko/commit/3e51582b4e98287c8ab4b8f01e02acd8ff1daf40))

## [0.18.1](https://github.com/parallelworks/piko/compare/v0.18.0...v0.18.1) (2026-12-29)


### Bug Fixes

* a -p run killed while its prompt is queued leaves its commands running ([#207](https://github.com/parallelworks/piko/issues/207)) ([922e3f6](https://github.com/parallelworks/piko/commit/922e3f6c56b82516f96a63321e2f8120d45813f3))
* a subagent fails with "stopped making progress" while the one it delegated to is still working ([#224](https://github.com/parallelworks/piko/issues/224)) ([afbaf82](https://github.com/parallelworks/piko/commit/afbaf82a12315e3b2d9d988d05ce25cf964d4f63))
* a subagent Send now moves to the background still shows as a running task ([#212](https://github.com/parallelworks/piko/issues/212)) ([c8a3eda](https://github.com/parallelworks/piko/commit/c8a3eda079c2f1dfac6a26edd6b0bff23bede84b))
* a subagent shows twice after Send now moves it to the background ([#206](https://github.com/parallelworks/piko/issues/206)) ([bc7a854](https://github.com/parallelworks/piko/commit/bc7a8541f2aac220fdee5b1d3ea6ba87377a465f))
* subagents fail with "stopped making progress" when you take a while to approve their calls ([#223](https://github.com/parallelworks/piko/issues/223)) ([f41a9e5](https://github.com/parallelworks/piko/commit/f41a9e55a36ac26de45cfddcbfa5e17bcab7bd59))

## [0.18.0](https://github.com/parallelworks/piko/compare/v0.17.0...v0.18.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **client:** new sessions open on the folders you last started in ([#205](https://github.com/parallelworks/piko/issues/205))
* several Antigravity accounts on one computer, chosen per session ([#202](https://github.com/parallelworks/piko/issues/202))
* **client:** AI accounts leave out the connections your organization shares ([#200](https://github.com/parallelworks/piko/issues/200))

### Features

* background commands keep running when their session unloads or pw updates ([#195](https://github.com/parallelworks/piko/issues/195)) ([40f5946](https://github.com/parallelworks/piko/commit/40f5946fea17c178264ca3c7797b72fd5d1789d2))
* **client:** new sessions open on the folders you last started in ([#205](https://github.com/parallelworks/piko/issues/205)) ([e683908](https://github.com/parallelworks/piko/commit/e68390841254b586c75e12894b7c37f038ed89fa))
* **client:** peek at a session from the list, and open it on what the peek read ([#197](https://github.com/parallelworks/piko/issues/197)) ([a50063d](https://github.com/parallelworks/piko/commit/a50063da7613cbd48877c1c82e3d61eac21207db))
* long subagents open at their latest messages and use less data while they run ([#201](https://github.com/parallelworks/piko/issues/201)) ([e2a11cb](https://github.com/parallelworks/piko/commit/e2a11cbd6ecdd7690ffa9f9922846a924259dad8))
* several Antigravity accounts on one computer, chosen per session ([#202](https://github.com/parallelworks/piko/issues/202)) ([d69f2cb](https://github.com/parallelworks/piko/commit/d69f2cb54cad5b7111929742762fd80b1ac99ea8))


### Bug Fixes

* background commands a -p run started keep running after it exits ([#204](https://github.com/parallelworks/piko/issues/204)) ([136fbf9](https://github.com/parallelworks/piko/commit/136fbf9b62be4605a9d90d0ff17e5185b08a8de3))
* **client:** AI accounts leave out the connections your organization shares ([#200](https://github.com/parallelworks/piko/issues/200)) ([bbb55bf](https://github.com/parallelworks/piko/commit/bbb55bf9321db3e1dc405c0cdfe4f6e9b0328562))

## [0.17.0](https://github.com/parallelworks/piko/compare/v0.16.1...v0.17.0) (2026-12-24)


### Features

* long sessions can keep starting subagents, with a daily limit you can change ([#192](https://github.com/parallelworks/piko/issues/192)) ([134662d](https://github.com/parallelworks/piko/commit/134662d52d330741552f64a94fc07027cfe74209))
* sandboxed Go builds reuse your Go build cache ([#188](https://github.com/parallelworks/piko/issues/188)) ([b89377d](https://github.com/parallelworks/piko/commit/b89377d263843a31c4b8772308ca5da66ecb8737))


### Bug Fixes

* a session doesn't show the PR it opened when a later step of the same command fails ([#199](https://github.com/parallelworks/piko/issues/199)) ([382a257](https://github.com/parallelworks/piko/commit/382a257c25b31fd5597b438141a068be3c3217c1))
* archiving or deleting the open session runs SessionStart hooks for a session you haven't used ([#196](https://github.com/parallelworks/piko/issues/196)) ([4116e92](https://github.com/parallelworks/piko/commit/4116e9217cfe90c4151f688d8dba140537d7131e))
* **client:** a new session moves to another machine when its computer disconnects ([#198](https://github.com/parallelworks/piko/issues/198)) ([a953210](https://github.com/parallelworks/piko/commit/a9532104f4e024ab649e2449b8b7ee6644ff4861))
* **client:** stopping a new session before its first message is read leaves you in an empty session ([#185](https://github.com/parallelworks/piko/issues/185)) ([57f5858](https://github.com/parallelworks/piko/commit/57f585832dddcb76581e9b143c173fdba4689689))
* **client:** stopping a new session before its first message is read undoes a permission mode or folder changed in it ([#193](https://github.com/parallelworks/piko/issues/193)) ([afbabd9](https://github.com/parallelworks/piko/commit/afbabd9dcf09e0f0008fef987568f3e57ee2cdc6))

## [0.16.1](https://github.com/parallelworks/piko/compare/v0.16.0...v0.16.1) (2026-12-24)


### Bug Fixes

* the web's command menu stays on "Loading commands…" while a message loads its session ([#183](https://github.com/parallelworks/piko/issues/183)) ([f8fdcea](https://github.com/parallelworks/piko/commit/f8fdcea936b9ca1056831fecd43ea84a13296034))

## [0.16.0](https://github.com/parallelworks/piko/compare/v0.15.0...v0.16.0) (2026-12-24)


### Features

* **client:** messages with images show as you send them, while the images upload ([#181](https://github.com/parallelworks/piko/issues/181)) ([8ba7b83](https://github.com/parallelworks/piko/commit/8ba7b83a34834ca49350325e1e3127cf253a6664))


### Bug Fixes

* a message runs twice when the computer is slow to answer and it is sent again ([#179](https://github.com/parallelworks/piko/issues/179)) ([7c3dce5](https://github.com/parallelworks/piko/commit/7c3dce5dd91a09a35a2e62dd942a26d7827ad69d))
* on Windows, a remote turn can change your settings through a path spelled as Git's bash spells it ([#180](https://github.com/parallelworks/piko/issues/180)) ([e604301](https://github.com/parallelworks/piko/commit/e604301ec61e9a3f3d4f0a35901120911dadc6a5))

## [0.15.0](https://github.com/parallelworks/piko/compare/v0.14.0...v0.15.0) (2026-12-23)


### ⚠ BREAKING CHANGES

* **client:** other sessions stay at a Claude Code limit when you switch to a connected account ([#178](https://github.com/parallelworks/piko/issues/178))

### Features

* /cost shows how much of a session went to AI, tools and waiting for you ([#168](https://github.com/parallelworks/piko/issues/168)) ([21fce75](https://github.com/parallelworks/piko/commit/21fce752ca48a4b8d803b39278cdf158aadf381d))


### Bug Fixes

* /security-review can't review a pull request that isn't checked out, and ignores --fix ([#169](https://github.com/parallelworks/piko/issues/169)) ([7545f09](https://github.com/parallelworks/piko/commit/7545f09e7fccb6a0c413cfff91aa0cedf46f369f))
* a remote turn refuses gh and git clone commands that only name a repository called piko ([#165](https://github.com/parallelworks/piko/issues/165)) ([1cb2cdf](https://github.com/parallelworks/piko/commit/1cb2cdfdecf4cd6974d31c544aecc1863d1eddb4))
* a renamed Claude Code account still shows its old name in sessions that saved it in different capitals ([#163](https://github.com/parallelworks/piko/issues/163)) ([19c0d4e](https://github.com/parallelworks/piko/commit/19c0d4e9b6aab2129a42215f077f1a645f27ea5a))
* a session links only the last PR when one command opens several ([#175](https://github.com/parallelworks/piko/issues/175)) ([24cf36c](https://github.com/parallelworks/piko/commit/24cf36c1d085b655d82e337926e0437d493b2ed9))
* a worktree session reads git where a subshell leaves it, not where its cd went ([#167](https://github.com/parallelworks/piko/issues/167)) ([5d86192](https://github.com/parallelworks/piko/commit/5d861929ac02cf5753b1a5da778f52439eba96c7))
* a worktree session refuses git -C with a variable read, looped over or hidden as the command runs ([#161](https://github.com/parallelworks/piko/issues/161)) ([a740e81](https://github.com/parallelworks/piko/commit/a740e8165c30b4cfc7d07ab4e1b6c4f0080a5404))
* an idle session stops showing how full its context is after an update or restart ([#177](https://github.com/parallelworks/piko/issues/177)) ([1bca810](https://github.com/parallelworks/piko/commit/1bca810c8a16f99041b75a9d09675c2bbc6a66fc))
* **client:** /rename on the web generates a name instead of asking for one ([#171](https://github.com/parallelworks/piko/issues/171)) ([93b0955](https://github.com/parallelworks/piko/commit/93b0955d052e211245024a0bec3081717a9c6375))
* **client:** a message already sent stays in the queue and can't be removed ([#173](https://github.com/parallelworks/piko/issues/173)) ([9f5afc6](https://github.com/parallelworks/piko/commit/9f5afc6f768a79268da2afb6bffa45b83f5307ef))
* **client:** a new session's missing directory is found only on sending, and the error doesn't name it ([#166](https://github.com/parallelworks/piko/issues/166)) ([bb716bf](https://github.com/parallelworks/piko/commit/bb716bf15eded4a941a772e980e3f28edb8e5399))
* **client:** other sessions stay at a Claude Code limit when you switch to a connected account ([#178](https://github.com/parallelworks/piko/issues/178)) ([aced405](https://github.com/parallelworks/piko/commit/aced40524e79cd5a88d13cbbac458241711eb0d0))
* no prompt is pinned while scrolling above the oldest prompt loaded in a long session ([#172](https://github.com/parallelworks/piko/issues/172)) ([3aea8db](https://github.com/parallelworks/piko/commit/3aea8db0d8a2635ec3b296e3cae24afa1ce1a88e))

## [0.14.0](https://github.com/parallelworks/piko/compare/v0.13.0...v0.14.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* organizations and members can turn Antigravity off ([#119](https://github.com/parallelworks/piko/issues/119))

### Features

* a Claude Code session names the model it runs on ([#128](https://github.com/parallelworks/piko/issues/128)) ([8ad037d](https://github.com/parallelworks/piko/commit/8ad037dddbd3b7d48b976d309970c94f782c4eb9))
* **daemon:** a client can attach a file of any type to a session for the agent to read with its tools ([#78](https://github.com/parallelworks/piko/issues/78)) ([1aac968](https://github.com/parallelworks/piko/commit/1aac968f3efb700c0487d328adc13063c94883f5))
* organizations and members can turn Antigravity off ([#119](https://github.com/parallelworks/piko/issues/119)) ([9721841](https://github.com/parallelworks/piko/commit/972184131835d4c2a6c337acc933f3c0b827d6ef))
* preview which files a rewind restores from the web, and accept the ones it can ([#156](https://github.com/parallelworks/piko/issues/156)) ([518c5be](https://github.com/parallelworks/piko/commit/518c5be088f78828129ed3b9132fdbeace8d75ec))
* rewind to prompts from before a conversation was compacted ([#152](https://github.com/parallelworks/piko/issues/152)) ([08f907f](https://github.com/parallelworks/piko/commit/08f907f06449de207c46e593f4aa0059f666c70d))
* run sessions on a Google AI plan through the Antigravity CLI ([#112](https://github.com/parallelworks/piko/issues/112)) ([6a23209](https://github.com/parallelworks/piko/commit/6a23209167b0d3f8c0daeeee78296c109c6526f3))


### Bug Fixes

* a message sent while Antigravity works can show as read before Antigravity has read it ([#148](https://github.com/parallelworks/piko/issues/148)) ([3f7e7c4](https://github.com/parallelworks/piko/commit/3f7e7c4a1d0f59b4e03e2b028046f5da5e0feef0))
* a worktree session reads git where a wrapper, an alias or a script runs it ([#146](https://github.com/parallelworks/piko/issues/146)) ([b450393](https://github.com/parallelworks/piko/commit/b450393e537cacf1315aba8b08b90a5282bef785))
* a worktree session refuses git when a command sets where it looks in a way its text doesn't show ([#149](https://github.com/parallelworks/piko/issues/149)) ([e5c98a9](https://github.com/parallelworks/piko/commit/e5c98a92ac166e352187c13fef28e88f1d08e860))
* a worktree session refuses git when a value set for one call hid the one git will use ([#157](https://github.com/parallelworks/piko/issues/157)) ([46583df](https://github.com/parallelworks/piko/commit/46583dfaabb612e22e962749474128f18e0abb08))
* an idle session doesn't show how full its context is until its next message ([#155](https://github.com/parallelworks/piko/issues/155)) ([86048f4](https://github.com/parallelworks/piko/commit/86048f4894f471a38fc67e225d6ade157fa666b8))
* **client:** /status and /cost on the start page are refused instead of showing your accounts ([#151](https://github.com/parallelworks/piko/issues/151)) ([945b38f](https://github.com/parallelworks/piko/commit/945b38fae356453db8cec3f07d4fe7c52848db5d))
* **client:** /usage on the start page is refused instead of showing your usage ([#150](https://github.com/parallelworks/piko/issues/150)) ([e6166fa](https://github.com/parallelworks/piko/commit/e6166fa1a4ed1327c2e8d0edb8e9d20bca5229d2))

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
