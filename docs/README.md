# OSCAR InferenceMesh Documentation (`docs/`)

This directory hosts the complete, self-contained [Hugo](https://gohugo.io/) documentation website for **OSCAR InferenceMesh**, alongside the original technical proposal PDF.

## Preview & Build Locally

Run all commands from the repository root (or omit `--source docs` when inside `docs/`):

```bash
# Start live local development server (http://localhost:1313/)
hugo server --source docs -D

# Build the production static site into docs/public/
hugo --source docs --minify

# Strict build check (fails on template warnings)
hugo --source docs --minify --panicOnWarning
```

No external Hugo themes, Git submodules, Node packages, or Dart Sass toolchain are required. Layouts, stylesheets, client-side search, dark/light theming, and the logo live self-contained inside `docs/layouts/` and `docs/static/`.

## Site Structure

| Path                                                   | Purpose                                                                                                                                          |
| :----------------------------------------------------- | :----------------------------------------------------------------------------------------------------------------------------------------------- |
| [`hugo.toml`](hugo.toml)                               | Hugo site configuration, Markdown/highlighting rules, JSON search index output, and local `[[module.mounts]]`.                                   |
| [`layouts/`](layouts/)                                 | Self-contained HTML templates, partials, heading/Mermaid render hooks, `index.json` search index, and `callout` shortcode.                       |
| [`static/`](static/)                                   | Stylesheet (`css/main.css`), vanilla JS (`js/main.js` — search, copy buttons, theme toggle, TOC scrollspy), and vector logo (`images/logo.svg`). |
| [`content/getting-started/`](content/getting-started/) | Overview, installation, quick start, and local Kind development guide.                                                                           |
| [`content/ecosystem/`](content/ecosystem/)             | Integrations (OSCAR, KServe, Envoy Gateway, vLLM), deployment topologies, and security model.                                                    |
| [`content/architecture/`](content/architecture/)       | Hexagonal Go layers, request lifecycle, routing & telemetry engine, elastic autoscaling, and multi-cluster federation.                           |
| [`content/guides/`](content/guides/)                   | Use cases, configuration & TUI guide, operations/troubleshooting, and benchmarking/testing.                                                      |
| [`content/reference/`](content/reference/)             | Complete CLI reference (`oscar-im` & `epp`), config & `--json` schemas, wire/REST protocols, Kubernetes resources, and scripts/examples catalog. |

## Foundational Documents

| File                                                 | Type         | Description                                                                                                                                                                                                                   |
| :--------------------------------------------------- | :----------- | :---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`Initial_Proposal_ES.pdf`](Initial_Proposal_ES.pdf) | PDF Document | Original Spanish technical proposal detailing the intelligent Endpoint Picker (EPP), Gateway API integration, and elastic autoscaling with OSCAR. Mounted automatically at `/Initial_Proposal_ES.pdf` in the built Hugo site. |
