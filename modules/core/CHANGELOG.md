# Changelog

## [0.9.2](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.9.1...modules/core/v0.9.2) (2027-01-02)


### 🔧 Chores

* **lint:** enable testifylint ([#6852](https://github.com/thomaspoignant/go-feature-flag/issues/6852)) ([3468de3](https://github.com/thomaspoignant/go-feature-flag/commit/3468de3a9d761b6500297e505a69ba2aa092d81e))

## [0.9.1](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.9.0...modules/core/v0.9.1) (2026-12-30)


### 🐛 Bug Fixes

* **core:** classify percentage rollouts by positive weights ([#6819](https://github.com/thomaspoignant/go-feature-flag/issues/6819)) ([fc39384](https://github.com/thomaspoignant/go-feature-flag/commit/fc393844c5455ee312b81ec78f572ac3431ea678))

## [0.9.0](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.8.5...modules/core/v0.9.0) (2026-12-29)


### 🚀 New Features

* **module/core:** add dependsOn to gate a flag on its parents ([#6800](https://github.com/thomaspoignant/go-feature-flag/issues/6800)) ([3d71aea](https://github.com/thomaspoignant/go-feature-flag/commit/3d71aeac699af108fb2f25e5176c62ffb7839937))


### 🔧 Chores

* Bump k8s.io/api from 0.37.3 to 0.37.4 ([#6712](https://github.com/thomaspoignant/go-feature-flag/issues/6712)) ([2a58a99](https://github.com/thomaspoignant/go-feature-flag/commit/2a58a997226d07d52ae568f155053b89d3f45050))
* **dependencies:** Bump github.com/diegoholiveira/jsonlogic/v3 ([#6757](https://github.com/thomaspoignant/go-feature-flag/issues/6757)) ([ac23bff](https://github.com/thomaspoignant/go-feature-flag/commit/ac23bff8b0649534c7ecdcc4f770d96f1e621b53))
* **dependencies:** Bump github.com/diegoholiveira/jsonlogic/v3 ([#6766](https://github.com/thomaspoignant/go-feature-flag/issues/6766)) ([c981fcb](https://github.com/thomaspoignant/go-feature-flag/commit/c981fcb086d80e01a238ac4f8d2dfed9f1b1ecd4))

## [0.8.5](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.8.4...modules/core/v0.8.5) (2026-12-21)


### 💨 Performances

* **core:** prepare JsonLogic rules once and reuse them ([#6699](https://github.com/thomaspoignant/go-feature-flag/issues/6699)) ([3e53fc8](https://github.com/thomaspoignant/go-feature-flag/commit/3e53fc86848c056441909bb3fed562555c84ff27))


### 🐛 Bug Fixes

* avoid mutating shared flag config during progressive rollout evaluation ([#6704](https://github.com/thomaspoignant/go-feature-flag/issues/6704)) ([68571fc](https://github.com/thomaspoignant/go-feature-flag/commit/68571fcf0d45cb4f683203146a90f459a86cab7f))

## [0.8.4](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.8.3...modules/core/v0.8.4) (2026-12-13)


### 🔧 Chores

* **core:** lower go directive to 1.26.0 ([#6690](https://github.com/thomaspoignant/go-feature-flag/issues/6690)) ([8fea20c](https://github.com/thomaspoignant/go-feature-flag/commit/8fea20c3902701bc9bb67c749ef47e55c8f797ed))

## [0.8.3](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.8.2...modules/core/v0.8.3) (2026-12-13)


### 💨 Performances

* **core:** cache the decoded JsonLogic query instead of re-parsing it on every evaluation ([#6565](https://github.com/thomaspoignant/go-feature-flag/issues/6565)) ([4b01ee5](https://github.com/thomaspoignant/go-feature-flag/commit/4b01ee52ecebff4a7cd6760623fbcb3f5a14b234))
* **core:** skip the JSON round trip for JsonLogic contexts that are already JSON-shaped ([#6578](https://github.com/thomaspoignant/go-feature-flag/issues/6578)) ([29ec5f2](https://github.com/thomaspoignant/go-feature-flag/commit/29ec5f217116dd03ba69439306fe1d099e32f1f9))


### 🐛 Bug Fixes

* **deps:** bump github.com/apache/thrift to v0.25.0 ([#6629](https://github.com/thomaspoignant/go-feature-flag/issues/6629)) ([f47b69f](https://github.com/thomaspoignant/go-feature-flag/commit/f47b69fe736cf967a41d38460f9cbdcc04d81ae9))
* **sonar:** resolve SonarCloud issues reported on main ([#6562](https://github.com/thomaspoignant/go-feature-flag/issues/6562)) ([7885c66](https://github.com/thomaspoignant/go-feature-flag/commit/7885c6697cecd698ecde426fa0971ab3e502ee52))


### 🔧 Chores

* Bump go-feature-flag/rules fork and TinyGo to 0.45.0 ([#6686](https://github.com/thomaspoignant/go-feature-flag/issues/6686)) ([8b7825a](https://github.com/thomaspoignant/go-feature-flag/commit/8b7825a56c04ec79aed8194f0aeec68f6740c7c1))
* **dependencies:** Bump github.com/diegoholiveira/jsonlogic/v3 ([#6592](https://github.com/thomaspoignant/go-feature-flag/issues/6592)) ([466dfb1](https://github.com/thomaspoignant/go-feature-flag/commit/466dfb10b8f62d0f5164daac610bf4f2767d1857))
* **dependencies:** Bump github.com/diegoholiveira/jsonlogic/v3 ([#6623](https://github.com/thomaspoignant/go-feature-flag/issues/6623)) ([0031997](https://github.com/thomaspoignant/go-feature-flag/commit/003199714e0605956d1b42c301ac181574dfef33))
* **dependencies:** Bump github.com/diegoholiveira/jsonlogic/v3 ([#6633](https://github.com/thomaspoignant/go-feature-flag/issues/6633)) ([443a2ed](https://github.com/thomaspoignant/go-feature-flag/commit/443a2ed8e11cdda671e3d7290f4f202773fed5c3))
* **dependencies:** Bump github.com/diegoholiveira/jsonlogic/v3 ([#6659](https://github.com/thomaspoignant/go-feature-flag/issues/6659)) ([61ef8b8](https://github.com/thomaspoignant/go-feature-flag/commit/61ef8b831e593871df13470744ebafcd30c591ad))

## [0.8.2](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.8.1...modules/core/v0.8.2) (2026-11-18)


### 🔧 Chores

* Bump go-feature-flag/rules fork in all modules ([#6529](https://github.com/thomaspoignant/go-feature-flag/issues/6529)) ([321d9c8](https://github.com/thomaspoignant/go-feature-flag/commit/321d9c8c06ba70328c48a071d76285bd775dc947))

## [0.8.1](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.8.0...modules/core/v0.8.1) (2026-11-17)


### 💨 Performances

* **core:** skip the JSON decode for queries that cannot be JSON objects ([#6459](https://github.com/thomaspoignant/go-feature-flag/issues/6459)) ([374b8fb](https://github.com/thomaspoignant/go-feature-flag/commit/374b8fba91992c2312dde4fef986dcde805cd979))
* cut allocations on the flag evaluation hot path ([#6441](https://github.com/thomaspoignant/go-feature-flag/issues/6441)) ([04bb570](https://github.com/thomaspoignant/go-feature-flag/commit/04bb570f01c6800f4c39095e7ab60529aee61df2))
* raise stack buffer for percentage variation names to 16 ([#6511](https://github.com/thomaspoignant/go-feature-flag/issues/6511)) ([28af32d](https://github.com/thomaspoignant/go-feature-flag/commit/28af32d73468c95d36b7f2d693b4f64c7849ef74))


### 🐛 Bug Fixes

* **core:** bump jsonlogic to v3.10.2 for GHSA-mw4w-7w23-cg45 ([#6515](https://github.com/thomaspoignant/go-feature-flag/issues/6515)) ([5ecd85d](https://github.com/thomaspoignant/go-feature-flag/commit/5ecd85d69887c2bd00d321070e619e31f57733a7))
* **core:** guard nil progressive rollout steps in IsValid ([#6438](https://github.com/thomaspoignant/go-feature-flag/issues/6438)) ([21d0320](https://github.com/thomaspoignant/go-feature-flag/commit/21d0320301e6acac8540995a0da85f5bf585e3e8))
* **core:** reject negative and non-finite percentages ([#6450](https://github.com/thomaspoignant/go-feature-flag/issues/6450)) ([c13da31](https://github.com/thomaspoignant/go-feature-flag/commit/c13da31092057154b68b821613742862eaff30eb))
* **core:** reject negative and non-finite progressive rollout percentages ([#6454](https://github.com/thomaspoignant/go-feature-flag/issues/6454)) ([22d7815](https://github.com/thomaspoignant/go-feature-flag/commit/22d7815a3eaf4a6db106de17e50d5706e3406e45))


### 🔧 Chores

* bump Go version across modules ([#6462](https://github.com/thomaspoignant/go-feature-flag/issues/6462)) ([6c4dcbb](https://github.com/thomaspoignant/go-feature-flag/commit/6c4dcbb21e65f227b8f09591ad9f207d524920aa))
* replace hairyhenderson/rules fork with go-feature-flag/rules ([#6512](https://github.com/thomaspoignant/go-feature-flag/issues/6512)) ([756767f](https://github.com/thomaspoignant/go-feature-flag/commit/756767fb73a17b7cc77f1938a950989989bd2c99))

## [0.8.0](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.7.2...modules/core/v0.8.0) (2026-11-02)


### 🚀 New Features

* migrate the relay proxy from echo v4 to v5 ([#6000](https://github.com/thomaspoignant/go-feature-flag/issues/6000)) ([27ef744](https://github.com/thomaspoignant/go-feature-flag/commit/27ef744d94cc3700e5f6c38f3b17de49b5f91db3))


### 💨 Performances

* **core:** cache the query context JSON and make the shared map explicit ([#6388](https://github.com/thomaspoignant/go-feature-flag/issues/6388)) ([9e482cc](https://github.com/thomaspoignant/go-feature-flag/commit/9e482ccaf9e3ad2bca198943950987ac1c305db9))
* **core:** convert the evaluation context once per flag evaluation ([#6385](https://github.com/thomaspoignant/go-feature-flag/issues/6385)) ([d6df28b](https://github.com/thomaspoignant/go-feature-flag/commit/d6df28be48a8aade17cfdef45da0abcbb3dbee61))


### 🔧 Chores

* Bump github.com/aws/aws-sdk-go-v2 from 1.43.7 to 1.43.8 ([#5953](https://github.com/thomaspoignant/go-feature-flag/issues/5953)) ([c1931fb](https://github.com/thomaspoignant/go-feature-flag/commit/c1931fb95064a1a2cb5c6c615aa5d3ff625b60fa))
* Bump github.com/aws/aws-sdk-go-v2 from 1.46.0 to 1.47.0 ([#6067](https://github.com/thomaspoignant/go-feature-flag/issues/6067)) ([04cba7c](https://github.com/thomaspoignant/go-feature-flag/commit/04cba7c83b5a097df1fb460daa0364ceadb75baf))
* Bump github.com/aws/aws-sdk-go-v2 from 1.47.0 to 1.47.1 ([#6154](https://github.com/thomaspoignant/go-feature-flag/issues/6154)) ([2f54b43](https://github.com/thomaspoignant/go-feature-flag/commit/2f54b43bc3ce4535fa7236a2a494cd4f2b7e82bc))
* Bump github.com/aws/aws-sdk-go-v2/config from 1.33.4 to 1.33.5 ([#6096](https://github.com/thomaspoignant/go-feature-flag/issues/6096)) ([83f71d5](https://github.com/thomaspoignant/go-feature-flag/commit/83f71d5f2987a77621c32035b80aee880dfbbaf3))
* Bump github.com/aws/aws-sdk-go-v2/service/s3 ([#6091](https://github.com/thomaspoignant/go-feature-flag/issues/6091)) ([9488035](https://github.com/thomaspoignant/go-feature-flag/commit/94880359b2e96d799edd58486b9edfb21ebba5c2))
* Bump github.com/aws/aws-sdk-go-v2/service/s3 ([#6123](https://github.com/thomaspoignant/go-feature-flag/issues/6123)) ([ba87b8d](https://github.com/thomaspoignant/go-feature-flag/commit/ba87b8d4d84e4a9bdf3d9f05016cb3ebf0b9b0c1))
* Bump github.com/aws/aws-sdk-go-v2/service/s3 ([#6230](https://github.com/thomaspoignant/go-feature-flag/issues/6230)) ([8f5654d](https://github.com/thomaspoignant/go-feature-flag/commit/8f5654d56cec20414c651a47dd5fc65f7945a135))
* Bump go.opentelemetry.io/otel/sdk from 1.46.0 to 1.47.0 ([#6216](https://github.com/thomaspoignant/go-feature-flag/issues/6216)) ([031d419](https://github.com/thomaspoignant/go-feature-flag/commit/031d4191f0ab8be2094afd83452b6c208021bcd0))
* Bump go.opentelemetry.io/otel/trace from 1.46.0 to 1.47.0 ([#6218](https://github.com/thomaspoignant/go-feature-flag/issues/6218)) ([6540241](https://github.com/thomaspoignant/go-feature-flag/commit/6540241b3ee985a1db38608b30b75fc440b36cf5))

## [0.7.2](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.7.1...modules/core/v0.7.2) (2026-07-01)


### 🐛 Bug Fixes

* apply scheduled rollout steps in chronological order ([#5534](https://github.com/thomaspoignant/go-feature-flag/issues/5534)) ([0fd2e8e](https://github.com/thomaspoignant/go-feature-flag/commit/0fd2e8e9d40eed456a0c68527bfa3233f4582cbc))


### 🔧 Chores

* Bump github.com/aws/aws-sdk-go-v2 from 1.41.10 to 1.41.11 ([#5409](https://github.com/thomaspoignant/go-feature-flag/issues/5409)) ([1badd80](https://github.com/thomaspoignant/go-feature-flag/commit/1badd804bb4232b034ccc59d15aee1cdee02e34d))
* Bump github.com/aws/aws-sdk-go-v2/service/s3 ([#5360](https://github.com/thomaspoignant/go-feature-flag/issues/5360)) ([9752a72](https://github.com/thomaspoignant/go-feature-flag/commit/9752a726b9e252e6262bfcf75066b0e32e4ec0ed))
* Bump github.com/aws/aws-sdk-go-v2/service/s3 ([#5410](https://github.com/thomaspoignant/go-feature-flag/issues/5410)) ([e9bf102](https://github.com/thomaspoignant/go-feature-flag/commit/e9bf102189c0708b72ee0487b05af8f32148681f))
* Bump github.com/aws/aws-sdk-go-v2/service/s3 ([#5490](https://github.com/thomaspoignant/go-feature-flag/issues/5490)) ([52994bd](https://github.com/thomaspoignant/go-feature-flag/commit/52994bdc6c85926a90eeb3dbc5d96e83c59a0476))
* Bump github.com/testcontainers/testcontainers-go ([#5511](https://github.com/thomaspoignant/go-feature-flag/issues/5511)) ([a772730](https://github.com/thomaspoignant/go-feature-flag/commit/a7727302bcf6f1dacc67c9014a15a9f4397c4ef5))
* Bump golang.org/x/net from 0.53.0 to 0.54.0 ([#5296](https://github.com/thomaspoignant/go-feature-flag/issues/5296)) ([b31655a](https://github.com/thomaspoignant/go-feature-flag/commit/b31655ac1ab8e12d6f9284b2f725d1cd74b80c3b))
* **dependencies:** Bump github.com/diegoholiveira/jsonlogic/v3 ([#5475](https://github.com/thomaspoignant/go-feature-flag/issues/5475)) ([ffb36b2](https://github.com/thomaspoignant/go-feature-flag/commit/ffb36b2d1420a31c321af9378dd3eadd224389d5))
* **dependencies:** Bump github.com/diegoholiveira/jsonlogic/v3 ([#5492](https://github.com/thomaspoignant/go-feature-flag/issues/5492)) ([0415c4e](https://github.com/thomaspoignant/go-feature-flag/commit/0415c4ec8782d9ac04b084e7a6ae9dae72586d56))

## [0.7.1](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.7.0...modules/core/v0.7.1) (2026-05-15)


### 💨 Performances

* **rule:** cache parsed nikunjy targeting query evaluators ([#5174](https://github.com/thomaspoignant/go-feature-flag/issues/5174)) ([7af8fc2](https://github.com/thomaspoignant/go-feature-flag/commit/7af8fc2f16d7a357bb378bc7c67aa07b0a5dceed))


### 🔧 Chores

* Bump github.com/aws/aws-sdk-go-v2 from 1.41.6 to 1.41.7 ([#5225](https://github.com/thomaspoignant/go-feature-flag/issues/5225)) ([c228000](https://github.com/thomaspoignant/go-feature-flag/commit/c228000d65edf4eefcaa86b5c2eb72790b6d22e2))
* Bump github.com/aws/aws-sdk-go-v2/config from 1.32.16 to 1.32.17 ([#5228](https://github.com/thomaspoignant/go-feature-flag/issues/5228)) ([977be4f](https://github.com/thomaspoignant/go-feature-flag/commit/977be4fbc82e52a3ac0a3fd6d6370d6f68dabcb7))
* **dependencies:** Bump github.com/diegoholiveira/jsonlogic/v3 ([#5250](https://github.com/thomaspoignant/go-feature-flag/issues/5250)) ([0511cc4](https://github.com/thomaspoignant/go-feature-flag/commit/0511cc48db49adf261147225958c533ae9cc6024))


### ⚙️ CI/CD

* zizmor 3 ([#5255](https://github.com/thomaspoignant/go-feature-flag/issues/5255)) ([4b4e03a](https://github.com/thomaspoignant/go-feature-flag/commit/4b4e03a5d5d396398dd633b999c30d618f56816b))

## [0.7.0](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.6.1...modules/core/v0.7.0) (2026-04-29)


### 🚀 New Features

* **modules/core:** add ConvertInternalFlagToDto converter ([#5177](https://github.com/thomaspoignant/go-feature-flag/issues/5177)) ([6d6b6a4](https://github.com/thomaspoignant/go-feature-flag/commit/6d6b6a4d810d738fa3ea47228bb6992984695e8e))


### 🔧 Chores

* Bump go.opentelemetry.io/otel/trace from 1.42.0 to 1.43.0 ([#5079](https://github.com/thomaspoignant/go-feature-flag/issues/5079)) ([9505e0b](https://github.com/thomaspoignant/go-feature-flag/commit/9505e0bf1139244123f3d683cfefb698305601e7))

## [0.6.1](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.6.0...modules/core/v0.6.1) (2026-03-13)


### 🔧 Chores

* bump Go version to 1.25.8 ([#4938](https://github.com/thomaspoignant/go-feature-flag/issues/4938)) ([09e24ee](https://github.com/thomaspoignant/go-feature-flag/commit/09e24eef81404ab377ca9b78b66af146b937bf3b))
* Bump go.opentelemetry.io/otel/sdk from 1.41.0 to 1.42.0 ([#4944](https://github.com/thomaspoignant/go-feature-flag/issues/4944)) ([ede0c19](https://github.com/thomaspoignant/go-feature-flag/commit/ede0c19d7452e55e9b8e27d1c929da9c0492a82a))

## [0.6.0](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.5.1...modules/core/v0.6.0) (2026-02-12)


### 🚀 New Features

* **core:** replace jsonlogic library with diegoholiveira/jsonlogic/v3 ([#4805](https://github.com/thomaspoignant/go-feature-flag/issues/4805)) ([c1b2948](https://github.com/thomaspoignant/go-feature-flag/commit/c1b2948ec41d8e1dad4e193da27226fa67b8267b))

## [0.5.1](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.5.0...modules/core/v0.5.1) (2026-02-11)


### 🔧 Chores

* use json-logic-go package with fix for in array partial match bug ([#4796](https://github.com/thomaspoignant/go-feature-flag/issues/4796)) ([5beeef4](https://github.com/thomaspoignant/go-feature-flag/commit/5beeef4521aa6965927b59a16954b4e76484cc78))

## [0.5.0](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.4.1...modules/core/v0.5.0) (2026-01-30)


### 🚀 New Features

* add compile-time interface checks ([#4699](https://github.com/thomaspoignant/go-feature-flag/issues/4699)) ([e4849d1](https://github.com/thomaspoignant/go-feature-flag/commit/e4849d196afc07b2a0466ccec55077ea4f2d1b64))
* **core:** merge Disable field in MergeRules for scheduled rollout ([#4726](https://github.com/thomaspoignant/go-feature-flag/issues/4726)) ([53c1b11](https://github.com/thomaspoignant/go-feature-flag/commit/53c1b11c4bfb158445fc73bce938d55460841120))


### 🐛 Bug Fixes

* error when JsonLogic panics ([#4713](https://github.com/thomaspoignant/go-feature-flag/issues/4713)) ([ac70a0a](https://github.com/thomaspoignant/go-feature-flag/commit/ac70a0ab693cbeb337c90e8cc81316605b3219b8))

## [0.4.1](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.4.0...modules/core/v0.4.1) (2026-01-20)


### 📚 Documentation

* **modules/core:** add migration notice to evaluation package ([#4667](https://github.com/thomaspoignant/go-feature-flag/issues/4667)) ([6bee4d3](https://github.com/thomaspoignant/go-feature-flag/commit/6bee4d3cdbc5c0bfa1bc9d94195291b244fbba7f))

## [0.4.0](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.3.1...modules/core/v0.4.0) (2026-01-19)


### 🚀 New Features

* Add cap to progressive rollout percentage ([#4634](https://github.com/thomaspoignant/go-feature-flag/issues/4634)) ([23c0fa4](https://github.com/thomaspoignant/go-feature-flag/commit/23c0fa4bb72e1d0c9785d709d74e762a40bd263d))


### 🐛 Bug Fixes

* **core:** include targetingKey in context map ([#4657](https://github.com/thomaspoignant/go-feature-flag/issues/4657)) ([9395a7a](https://github.com/thomaspoignant/go-feature-flag/commit/9395a7a448749b832c0fcc0524244ed554886137))


### 🔧 Chores

* Bump github.com/aws/aws-sdk-go-v2/service/s3 ([#4613](https://github.com/thomaspoignant/go-feature-flag/issues/4613)) ([a8e9b13](https://github.com/thomaspoignant/go-feature-flag/commit/a8e9b136eb972da636726525bffc1c2f86fcb432))

## [0.3.1](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.3.0...modules/core/v0.3.1) (2026-01-09)


### 🐛 Bug Fixes

* Wrong rule checked in scheduled rollout ([#4471](https://github.com/thomaspoignant/go-feature-flag/issues/4471)) ([8eaf4ac](https://github.com/thomaspoignant/go-feature-flag/commit/8eaf4acf1e427cfc828457500b0ab44d3f634a8b))


### 🔧 Chores

* Bump k8s.io/api from 0.34.2 to 0.34.3 ([#4464](https://github.com/thomaspoignant/go-feature-flag/issues/4464)) ([7c947e6](https://github.com/thomaspoignant/go-feature-flag/commit/7c947e68ec359dbf2afbb1ac80ccbd31c56982cb))
* Bump k8s.io/api from 0.34.3 to 0.35.0 ([#4517](https://github.com/thomaspoignant/go-feature-flag/issues/4517)) ([631144b](https://github.com/thomaspoignant/go-feature-flag/commit/631144b01a33c2531ab4d2160be908d96a80347f))
* Code cleaning following sonar recommendation - part 2 ([#4470](https://github.com/thomaspoignant/go-feature-flag/issues/4470)) ([cee1dd7](https://github.com/thomaspoignant/go-feature-flag/commit/cee1dd71a571da3b8048b1469f21c7a251466766))
* fix some tests ([#4475](https://github.com/thomaspoignant/go-feature-flag/issues/4475)) ([2346f6e](https://github.com/thomaspoignant/go-feature-flag/commit/2346f6e179db302d61ca5fb6aa6ab26f577970ca))
* **test:** improve test coverage for core modules ([#4476](https://github.com/thomaspoignant/go-feature-flag/issues/4476)) ([7d96999](https://github.com/thomaspoignant/go-feature-flag/commit/7d96999d7a947d45e2e42df3d7fa88169fbbe9c9))

## [0.3.0](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.2.0...modules/core/v0.3.0) (2025-12-09)


### 🚀 New Features

* allow empty evaluation context for flags that don't require bucketing ([#3962](https://github.com/thomaspoignant/go-feature-flag/issues/3962)) ([0564b06](https://github.com/thomaspoignant/go-feature-flag/commit/0564b0680ec6da62bd012fbb3cafa8fb20d20d2c))
* Support x-api-key header for authentication ([#4347](https://github.com/thomaspoignant/go-feature-flag/issues/4347)) ([3ca07a8](https://github.com/thomaspoignant/go-feature-flag/commit/3ca07a8fa49522aa8b348bb5314a6f503dfa9778))


### 🔧 Chores

* Bump github.com/aws/aws-sdk-go-v2/service/s3 ([#4263](https://github.com/thomaspoignant/go-feature-flag/issues/4263)) ([3944a49](https://github.com/thomaspoignant/go-feature-flag/commit/3944a491413056d903236573fbf5a75fc7336dd9))
* Bump github.com/aws/aws-sdk-go-v2/service/s3 ([#4326](https://github.com/thomaspoignant/go-feature-flag/issues/4326)) ([927e392](https://github.com/thomaspoignant/go-feature-flag/commit/927e392662eaad75f33bd88275c566a465d02446))

## [0.2.0](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.1.4...modules/core/v0.2.0) (2025-11-03)


### 🚀 New Features

* Support nested property access in bucketingKey ([#4198](https://github.com/thomaspoignant/go-feature-flag/issues/4198)) ([284638d](https://github.com/thomaspoignant/go-feature-flag/commit/284638d019eee39a93aee213dcc729ce9ebcd33f))

## [0.1.4](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.1.3...modules/core/v0.1.4) (2025-10-14)


### 🔧 Chores

* adding missing comments ([#4090](https://github.com/thomaspoignant/go-feature-flag/issues/4090)) ([2ca2369](https://github.com/thomaspoignant/go-feature-flag/commit/2ca2369d16ede4a5bcf0206fd71e1fb8eed7fd0c))

## [0.1.3](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.1.2...modules/core/v0.1.3) (2025-10-14)


### 🔧 Chores

* adding missing comments ([#4087](https://github.com/thomaspoignant/go-feature-flag/issues/4087)) ([6a3ba2d](https://github.com/thomaspoignant/go-feature-flag/commit/6a3ba2df51d3ee0248943b79042132050b8ca876))

## [0.1.2](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.1.1...modules/core/v0.1.2) (2025-10-14)


### 🔧 Chores

* adding comments ([#4084](https://github.com/thomaspoignant/go-feature-flag/issues/4084)) ([1be1312](https://github.com/thomaspoignant/go-feature-flag/commit/1be131211ad85fc072ad5125fe8e5c87590711b9))

## [0.1.1](https://github.com/thomaspoignant/go-feature-flag/compare/modules/core/v0.1.0...modules/core/v0.1.1) (2025-10-14)


### 🔧 Chores

* **repo:** Create an evaluation go module ([#4079](https://github.com/thomaspoignant/go-feature-flag/issues/4079)) ([2305959](https://github.com/thomaspoignant/go-feature-flag/commit/230595939b35e9472a422e0b265fb450b20d3651))

## 0.1.0 (2025-10-10)


### 🔧 Chores

* initial release please setup ([#4028](https://github.com/thomaspoignant/go-feature-flag/issues/4028)) ([081e1ab](https://github.com/thomaspoignant/go-feature-flag/commit/081e1aba45f7d32073802ddceb3790766c6ef4ea))
