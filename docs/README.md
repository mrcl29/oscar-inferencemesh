# OSCAR InferenceMesh Documentation (`docs/`)

This directory hosts the complete, self-contained [Hugo](https://gohugo.io/) documentation website for **OSCAR InferenceMesh**.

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
| [`content/getting-started/`](content/getting-started/) | Overview, installation, and quick start guide.                                                                                                   |
| [`content/cli/`](content/cli/)                         | Prominent CLI & configuration section: `oscar-im` commands/flags, `config.yaml` & TUI guide, and `epp` runtime env vars.                         |
| [`content/ecosystem/`](content/ecosystem/)             | Integrations (OSCAR, KServe, Envoy Gateway, vLLM), deployment topologies, and security model.                                                    |
| [`content/architecture/`](content/architecture/)       | Request lifecycle, routing & telemetry engine, elastic autoscaling, and multi-cluster federation.                                                |
| [`content/guides/`](content/guides/)                   | Production use cases and operations/troubleshooting guides.                                                                                      |
| [`content/reference/`](content/reference/)             | Config & `--json` schemas, wire/REST protocols, Kubernetes resources, and production scripts/examples catalog.                                   |
