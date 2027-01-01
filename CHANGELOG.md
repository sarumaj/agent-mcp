# Changelog

All notable changes to this project are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

<!-- markdownlint-disable MD013 -->

## Unreleased

## 0.1.1 - 2027-01-01

### Fixed

- **release:** 0.1.0's release stopped at its tests and published no binaries: a test counted the stopped leftover of `heavy_run` as running (a zombie in CI's container). This is the first release with binaries.

## 0.1.0 - 2027-01-01

### Added

- the MCP server on stdio with the tools `knowledge_search`, `knowledge_get`, `ci_failures`, `pr_status`, `board_context` and `heavy_run`
- settings from the environment and an optional JSON file; the Forgejo token from `FORGEJO_TOKEN` or fj's key file
- static release binaries for linux/amd64 and linux/arm64 with checksums
