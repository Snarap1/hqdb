# 04: hqdb check validates references

Status: done

`check.checkProfile` runs `secrets.Check(p, config.SecretFiles())` after `config.Validate`, so `--no-probe` reports a `${file:MISSING}` password without touching anything, and a removed reference form is reported with its replacement.
Probe mode resolves for real through `adapters.Open`, which is where the value is actually read.
