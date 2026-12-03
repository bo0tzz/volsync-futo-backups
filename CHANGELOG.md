# Changelog

## [0.2.0](https://github.com/futo-org/volsync-futo-backups/compare/v0.1.0...v0.2.0) (2026-12-03)


### ⚠ BREAKING CHANGES

* the image and chart moved to ghcr.io/futo-org/volsync-futo-backups and oci://ghcr.io/futo-org/charts/volsync-futo-backups, and the annotations moved from volsync-futo-backups.bo0tzz.me/ to backups.futo.tech/. After upgrading, rename the annotations on your ReplicationSources and ReplicationDestinations, and on the Secrets the operator manages so that it keeps their credentials and repository pins.

### Features

* move to futo-org ([#26](https://github.com/futo-org/volsync-futo-backups/issues/26)) ([4cb9889](https://github.com/futo-org/volsync-futo-backups/commit/4cb98897a1c84b53af45025dac9b9d79f2fa057a))


### Bug Fixes

* check readiness in the background ([#6](https://github.com/futo-org/volsync-futo-backups/issues/6)) ([8c4332f](https://github.com/futo-org/volsync-futo-backups/commit/8c4332fab2cc4c01a072b10765445d45b53e7767))

## 0.1.0 (2026-12-03)


### Features

* add a helm chart ([65480b8](https://github.com/bo0tzz/volsync-futo-backups/commit/65480b869224d08e5df3f4d714ce0eba28c3eb81))
* client for the standalone's restic endpoint API ([7602949](https://github.com/bo0tzz/volsync-futo-backups/commit/7602949394927cf10f5d68b6235bedf6c2bcb164))
* decide how a Secret gets its endpoint ([9c28672](https://github.com/bo0tzz/volsync-futo-backups/commit/9c28672f21b97a0d8f820001907271c7daa1ccda))
* derive endpoint names ([f7e5082](https://github.com/bo0tzz/volsync-futo-backups/commit/f7e5082a1e5633ceb9b6ab24f99007fac2c37908))
* find the standalone by its Service's named ports ([8690ecd](https://github.com/bo0tzz/volsync-futo-backups/commit/8690ecd537ba536a4878850473b72ea13280cb0b))
* find the standalone through its service ([0eaf1c5](https://github.com/bo0tzz/volsync-futo-backups/commit/0eaf1c5d1bfc80eb2c4b9a2e0f601d44516a5e03))
* reconcile restic Secrets against the standalone ([ae088bb](https://github.com/bo0tzz/volsync-futo-backups/commit/ae088bbfbd6bb397d0a09dd0e237a1ac873c0348))
* track probes, rotations and creates in memory ([1209b76](https://github.com/bo0tzz/volsync-futo-backups/commit/1209b761b118d7d072144842c647dbbd7cfd7c70))


### Bug Fixes

* count only the cloud backend and prove the repository list is whole ([4809c80](https://github.com/bo0tzz/volsync-futo-backups/commit/4809c80ae3b4a60321418eff95d48c00039ec12b))
* distrust a repository list with offline repositories and limit every rotation ([d9b382d](https://github.com/bo0tzz/volsync-futo-backups/commit/d9b382d9f7993db50d2bb390d744eedacd64bbb4))
* keep known credentials, limit lost rotations and record creates before sending them ([34fbb21](https://github.com/bo0tzz/volsync-futo-backups/commit/34fbb21aa6ee895bb459c562f236eef59f9078de))
* log when the operator becomes ready again ([4041876](https://github.com/bo0tzz/volsync-futo-backups/commit/4041876e4e0d9ef84343727a99722ff858d37d36))
* relist attachable repositories after the full list too ([8100329](https://github.com/bo0tzz/volsync-futo-backups/commit/810032918f40aefbe5ca3e801626efe4102ac965))
* relist attachable repositories before endpoints ([38c2c9f](https://github.com/bo0tzz/volsync-futo-backups/commit/38c2c9fe12868ea216166c0e0a21a635ca7e3c87))
* relist endpoints after the full list and attach only the sole repository with the name ([68c9456](https://github.com/bo0tzz/volsync-futo-backups/commit/68c9456cf6978f4ee5c0470af36cc78c5730e153))
* require a complete repository list before attaching by name or creating ([b33ff1e](https://github.com/bo0tzz/volsync-futo-backups/commit/b33ff1ec8ea4f1500b1145f9c142c27a6eff05a7))
* retry failing Secrets at least once a resync period ([913ca8b](https://github.com/bo0tzz/volsync-futo-backups/commit/913ca8b6f34771815a057197eb4e774020f51eb0))
