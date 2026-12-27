# Changelog

## [0.2.0](https://github.com/Elven9/fetching-engine/compare/v0.1.0...v0.2.0) (2026-12-27)


### Features

* **api:** add Observer and per-request fetch summary logging ([a034d3c](https://github.com/Elven9/fetching-engine/commit/a034d3cb5a446915b24abd33c3e88a6d86a14262))
* **app:** wire metrics, component loggers and the ops listener ([ac25782](https://github.com/Elven9/fetching-engine/commit/ac25782b309c1bc32298167935e4f58dd151d282))
* **deploy:** add Compose deployment for engine and Reader ([65a948b](https://github.com/Elven9/fetching-engine/commit/65a948bf6dbf4b66c3a823aee0d8d42e8e1909b4))
* **metrics:** add Prometheus metrics package and observers ([9d0b78c](https://github.com/Elven9/fetching-engine/commit/9d0b78c2bcdc23a47a04c3bcb91b0d9b3dbb8791))
* **ops:** add ops handler for /metrics and /healthz ([0e44f3b](https://github.com/Elven9/fetching-engine/commit/0e44f3b58e4bb1036ec1cd8cfd6b647d273e2806))
* **reader:** inject logger and redact the advisory warning line ([d9fbac5](https://github.com/Elven9/fetching-engine/commit/d9fbac56ba04ea03bfdfa81b59fd01ad4d46c692))
* **redact:** add host and path redaction for target URLs ([baf9aa7](https://github.com/Elven9/fetching-engine/commit/baf9aa76f2cdd9116f2550526db287c20020786c))
* **scheduler:** add Attempts and QueueWait to FetchResult ([4aecc25](https://github.com/Elven9/fetching-engine/commit/4aecc25e47e0c77f3caad63e2ef8916a187804ed))
* **scheduler:** log v0.2 scheduler events on an injected logger ([68aca3a](https://github.com/Elven9/fetching-engine/commit/68aca3a608ae3e033c1658e447d10e625e032594))
* **scheduler:** report events to an Observer and expose Gauges ([65729ba](https://github.com/Elven9/fetching-engine/commit/65729ba83d0b5947d99f478d61127873477099a7))
* **server:** add -version and linker-set build info ([edab295](https://github.com/Elven9/fetching-engine/commit/edab2953ab0275e5f87018bc8f67bf58373e76b4))
* **server:** add healthcheck subcommand ([3485bf3](https://github.com/Elven9/fetching-engine/commit/3485bf3b6fc45c6f0eba016b30e5cc450740e7c6))
* **server:** tag main's own log lines with component=app ([4e18231](https://github.com/Elven9/fetching-engine/commit/4e18231ffec7308b3e0874480d8df13cee18ab6e))

## 0.1.0 (2026-12-26)


### Features

* add shared v0.1 component contracts ([cda3bf0](https://github.com/Elven9/fetching-engine/commit/cda3bf071d314d3d9fac376d150ad3b2e15db607))
* **admission:** build tasks from fetch requests ([29e4ac2](https://github.com/Elven9/fetching-engine/commit/29e4ac286ef7dc41cd495a28507777cad13f4907))
* **api:** add HTTP API server with fetch and blob routes ([e68875b](https://github.com/Elven9/fetching-engine/commit/e68875b0778276cc797fbe2d33143c32ce1456e6))
* **blob:** add filesystem store ([6e61390](https://github.com/Elven9/fetching-engine/commit/6e61390b068a3eea99cc308ece98384b5266f89d))
* **executor:** parse secrets file and resolve identities ([475f38e](https://github.com/Elven9/fetching-engine/commit/475f38eaf4cece89b2d7bff5f59d21beb64828ab))
* **executor:** run one attempt with exact channel rules ([b6c2c33](https://github.com/Elven9/fetching-engine/commit/b6c2c331a548e0714294f0fbb597e2a37c5d385a))
* **executor:** transcode text responses to UTF-8 ([ec45bbe](https://github.com/Elven9/fetching-engine/commit/ec45bbec8003e1fb9985de96960abbb3d5cb3199))
* **httpbackend:** add uTLS HTTP backend with private-network check ([9954b28](https://github.com/Elven9/fetching-engine/commit/9954b285c04cec3c015f6db9deba9ef45596e692))
* **profile:** add shared glob matchers ([fbf16b8](https://github.com/Elven9/fetching-engine/commit/fbf16b81789d81a79c254a97960d0c0421ca2965))
* **profile:** load and validate the profile file ([5b6240a](https://github.com/Elven9/fetching-engine/commit/5b6240a2fa85f95d844c994e4262d0a9229c1672))
* **reader:** add Jina Reader backend adapter ([73414bc](https://github.com/Elven9/fetching-engine/commit/73414bced97c30b68233fcde1d503c35ece7e1a6))
* **scheduler:** add in-memory scheduler with pacing and retries ([ca06521](https://github.com/Elven9/fetching-engine/commit/ca06521c92cf070188dd53faed103cbac8bb8157))
* **server:** add a log level setting ([779ae03](https://github.com/Elven9/fetching-engine/commit/779ae03583dc9fa55a5dd6bed03d99fd119c1ff1))
* **server:** wire v0.1 components into a runnable server ([276abbf](https://github.com/Elven9/fetching-engine/commit/276abbf7ba6c2dcf88d98ce96b11f3fec9c66684))


### Bug Fixes

* **blob:** omit expires_at from metadata when no expiry is set ([9ef1e59](https://github.com/Elven9/fetching-engine/commit/9ef1e59897d5ef7936602cf638b8d428ee17ce9e))
* **profile:** reject browser engine with html output ([743b487](https://github.com/Elven9/fetching-engine/commit/743b487263192a9b2d4d4fea181508dee7745aaa))
* **reader:** send cookies via header and read body per respondWith ([b7efd0b](https://github.com/Elven9/fetching-engine/commit/b7efd0ba3313e5f726aa12858b5960c891cb17af))
