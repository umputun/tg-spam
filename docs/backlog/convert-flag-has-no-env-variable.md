---
worth: yes
where: app/main.go:options.Convert
added: 2026-12-05
---
# --convert has no CONVERT env variable

`--convert` is the documented way to stop the text-file migrations (README "Migration Control"), but unlike
the other flags around it in `options` it has no `env:"CONVERT"` tag, so `CONVERT=disabled` in a compose
`environment:` section is ignored and the only way to set it in Docker is `command:`. 727479e2, which added
the flag, gives no reason for leaving it out.

Fix: add the tag, update the README options table to match `--help`. Found reviewing #491, where
`--convert=disabled` is the workaround for the dictionary wipe.
