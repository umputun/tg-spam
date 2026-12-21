---
worth: maybe
where: app/webapi/assets/components/heads.html
added: 2026-12-21
---
# settings save falls back to a native GET when htmx does not load

Every web page loads htmx from `https://unpkg.com/htmx.org@2.0.10/dist/htmx.min.js`. The settings form
declares `method="PUT"`, which browsers do not support, so when htmx is missing the Save button submits a
native `GET /config?...` and nothing is saved. The e2e-ui job on PR #504 failed this way once in
`TestSettings_ProhibitedLangsPersists` (seven other saves in the same run went out as `PUT`), and a rerun
passed; it was the only e2e-ui failure in the 60 runs before it. That htmx failed to load from the CDN on
that page is an inference: the CI log shows the GET, not the browser's network. Options: serve htmx from the
app's own assets (no CDN dependency for users either), or have the e2e helpers wait for `window.htmx` so a
load failure reports as such.
