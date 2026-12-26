# Changelog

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
