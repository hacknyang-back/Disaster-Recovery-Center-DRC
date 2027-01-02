# HackNyang DRC · Noah

**Restore files to find out whether a backup is usable.**

[Windows v0.4.1](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases/tag/v0.4.1)　·　[Linux v0.6.0](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases/tag/v0.6.0)　·　Windows x64 · Linux amd64　·　[한국어](README.md)

**Quick start**　Choose the Windows 0.4.1 installer or ZIP. For Linux 0.6.0, extract the separate archive and run install.sh.

Restore a Windows folder to a new location. On Linux, use a database drill to distinguish a completed backup from a successful recovery.

<p align="center"><img src="docs/img/home.png" width="620" alt="HackNyang DRC · Noah — Restore files to find out whether a backup is usable."></p>

<details>
<summary><strong>Files and SHA-256</strong></summary>

#### [Windows v0.4.1](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases/tag/v0.4.1) · 2027-01-01 UTC

- [noah-0.4.1-windows-amd64.zip](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases/download/v0.4.1/noah-0.4.1-windows-amd64.zip)  
  SHA-256 `c0560dda3a7d0c7733423cbb3510c83f014bbef5020441171ef9aa3c0528b70c`
- [noah-setup-0.4.1.exe](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases/download/v0.4.1/noah-setup-0.4.1.exe)  
  SHA-256 `8799f898fea12da07510ad3f0ed86fc615215b149d2e26e9da20506b6cd73b26`

[SHA256SUMS-windows](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases/download/v0.4.1/SHA256SUMS-windows)

#### [Linux v0.6.0](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases/tag/v0.6.0) · 2026-12-27 UTC

- [noah-0.6.0-linux-amd64.tar.gz](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases/download/v0.6.0/noah-0.6.0-linux-amd64.tar.gz)  
  SHA-256 `ed035a3e33740a458bd0d38dfbb9fd0c02b6e3f8ee611ca5cfed2a0b2c67d9c6`

[SHA256SUMS](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/releases/download/v0.6.0/SHA256SUMS)

Before launch, compare your file’s SHA-256 with the matching value above.

</details>

<details>
<summary><strong>Test results, limitations and development history</strong></summary>

Tests covered isolated MinIO, cross-OS restores, VSS and a 120-minute run. External cloud storage and eight-hour loads remain untested.

[Windows](docs/windows/README.md) · [Linux](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/blob/0d5ae0341450495a2b27c6e287b261f2e078fc9e/README.md) · [Tests](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/blob/1948b8b8d161585053f15174a0d3e1040d6eb202/docs/windows/STATUS.md) · [History](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/blob/1948b8b8d161585053f15174a0d3e1040d6eb202/CHANGELOG.md) · [Roadmap & gaps](https://github.com/hacknyang-back/Disaster-Recovery-Center-DRC/blob/1948b8b8d161585053f15174a0d3e1040d6eb202/ROADMAP.md)

</details>
