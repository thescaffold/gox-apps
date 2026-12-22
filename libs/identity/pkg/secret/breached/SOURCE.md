# breached.txt.gz

The offline list of breached passwords that `IDENTITY_PASSWORD_STRICT` checks.

- Source: [SecLists](https://github.com/danielmiessler/SecLists),
  `Passwords/Common-Credentials/Pwdb_top-1000000.txt`, fetched 2026-11-06.
- Licence: MIT, Copyright (c) 2018 Daniel Miessler.
- Kept: entries of 10 to 72 printable ASCII characters (151,468), sorted
  byte-wise and de-duplicated. Shorter entries are refused by the strict
  length rule anyway, and longer ones by its 72-character limit.

To refresh (or to follow a change to the strict lengths), filter the new file
the same way:

```sh
LC_ALL=C awk 'length($0)>=10 && length($0)<=72 && $0 ~ /^[ -~]+$/' Pwdb_top-1000000.txt \
  | LC_ALL=C sort -u | gzip -9 > breached.txt.gz
```
