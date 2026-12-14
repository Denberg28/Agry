# Known Issues & Limitations

## Verification Boundaries (v0.1.0-rc.1)
1. **Physical Windows Hardware Validation Pending (Gate E — BLOCKED)**:
   - Native Windows x64 compilation and `/api/v1/health` startup are verified on GitHub Actions `windows-latest`, and full UI flows are verified in a headless browser against the compiled binary.
   - Real Windows 10/11 booth testing with a physical 80mm/58mm thermal printer, USB keyboard-wedge scale/barcode scanner, and multi-laptop LAN router has not yet been performed on physical equipment. Until executed per `docs/TESTING.md` §3, this release remains a **Test Candidate (`0.1.0-rc.1`)**.

## Design Limitations (By Scope for MVP v0.1.0)
1. **Unsigned Windows Executable**: `agry.exe` is not Authenticode code-signed (budget / free-first constraint). Windows SmartScreen may show "Windows protected your PC" on first run; operators click *More info -> Run anyway* or verify the published `SHA256SUMS.txt`.
2. **Direct COM/USB Scale & Raw ESC/POS Spooler Drivers Not Bundled**: Hardware interop uses universal OS-native mechanisms (keyboard-wedge `SKU*WEIGHT` input, Windows print dialog with `@media print` 80mm formatting, and `.txt` receipt export).
3. **Single-Writer Local SQLite Topology**: All LAN stations connect to one host PC running `agry.exe`. Multi-master offline sync across disconnected laptops is out of scope for v0.1.0.
4. **LAN Transport Security**: Local LAN mode uses plain HTTP on a trusted private booth network, optionally gated for writes by `AGRY_LAN_PIN` (`X-Agry-Pin`). Do not expose port `8787` directly to the public internet.
