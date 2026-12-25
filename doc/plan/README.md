# Plans

Execution plans for agents implementing the fetch engine, one directory per version
(`v0.1/`, ...), one file per component.

- **Purpose.** Each plan fixes a component's interfaces, behavior and error codes well enough
  that an agent can implement and test it without guessing.
- **Lifetime.** A plan is the source of truth only until its component is built. After that,
  **the code and its behavioral tests are the source of truth**. Plans are not kept in sync
  with the code. Read them as the record of intent, not as documentation.
- **Changes.** If implementation shows a plan is wrong, fix the code and its tests, and update
  the plan only while the version is still in progress.
- **Architecture.** The high-level design that plans implement lives in `doc/<version>-design.md`.
