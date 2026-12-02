# Deployment

## Platform: GitHub Releases + GitHub Pages (`$0/month` Zero-Server Stack)

## URLs
- **Source & Releases**: `https://github.com/truongqv12/tokgon`
- **Landing Site & Interactive Architecture Maps**: `https://truongqv12.github.io/tokgon/`
- **Interactive Workflow Map**: `https://truongqv12.github.io/tokgon/workflow.html`
- **Interactive Architecture Map**: `https://truongqv12.github.io/tokgon/architecture.html`

## Deploy Commands
- **Landing Site (Automatic on `main` push)**: `.github/workflows/pages.yml` (`actions/deploy-pages@v4`)
- **6-Target Cross-Platform Static Binaries (Automatic on `v*` tag push)**: `.github/workflows/release.yml`
  ```bash
  git tag v1.0.0 && git push origin v1.0.0
  ```

## Environment Variables
- None required for GitHub Pages or GitHub Releases (uses built-in `GITHUB_TOKEN` OIDC permissions).

## Rollback
- **Binary Release**: Users can pin any version via `TOKGON_VERSION=v1.0.0` in `install.sh` / `install.ps1`.
- **Pages Site**: Revert commit on `main` or re-run any previous successful `Deploy Tokgon Landing Site to GitHub Pages` workflow run.
