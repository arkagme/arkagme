# Fonts

The site's three faces, subset to printable ASCII plus `· – — ’ ← →`, about 22 KB together.
All are SIL OFL 1.1; the licences sit next to the files.

| File | Face | Used for |
|---|---|---|
| `grotesk-700.woff2` | Space Grotesk 700 | name, sticker, numbers |
| `mono-400.woff2` | JetBrains Mono 400 | labels and notes |
| `serif-400.woff2` | Source Serif 4 400 | bio |

To rebuild (copy that uses a character outside the set needs it added to `--unicodes`):

```sh
for p in space-grotesk jetbrains-mono source-serif-4; do npm pack @fontsource/$p && mkdir -p $p && tar xzf fontsource-$p-*.tgz -C $p; done
pip install fonttools brotli
sub() { pyftsubset "$1" --unicodes="U+0020-007E,U+00B7,U+2013,U+2014,U+2019,U+2190,U+2192" \
  --flavor=woff2 --layout-features='kern,liga,tnum' --output-file="$2"; }
sub space-grotesk/package/files/space-grotesk-latin-700-normal.woff2 gen/fonts/grotesk-700.woff2
sub jetbrains-mono/package/files/jetbrains-mono-latin-400-normal.woff2 gen/fonts/mono-400.woff2
sub source-serif-4/package/files/source-serif-4-latin-400-normal.woff2 gen/fonts/serif-400.woff2
```
