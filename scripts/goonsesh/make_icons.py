"""Regenerates Goonsesh Server's icons from the goonsesh logo (scripts/goonsesh/logo-source.png).

    python3 scripts/goonsesh/make_icons.py      (needs Pillow)

- cmd/goonsesh/appicon.png   macOS app icon: rounded body on Apple's grid, transparent margin
- cmd/goonsesh/tray.png      menu bar / tray: the white cloud with the pink lettering only —
                             the pink square cut away, the sparkles outside the cloud dropped
- internal/goonsesh/setupui/icon.png, ui/v2.5/public/*   rounded window / browser-tab icons
"""
import os
from collections import deque

from PIL import Image, ImageDraw

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
logo = Image.open(os.path.join(HERE, "logo-source.png")).convert("RGBA")


def rounded_mask(size, radius, scale=4):
    big = Image.new("L", (size * scale, size * scale), 0)
    ImageDraw.Draw(big).rounded_rectangle((0, 0, size * scale - 1, size * scale - 1), radius * scale, fill=255)
    return big.resize((size, size), Image.LANCZOS)


def rounded(size, radius):
    out = Image.new("RGBA", (size, size), (0, 0, 0, 0))
    out.paste(logo.resize((size, size), Image.LANCZOS), (0, 0), rounded_mask(size, radius))
    return out


def cloud():
    """The white cloud and its lettering. The background is the pink reachable from the edge
    without crossing white (green channel: ~60 on the pink, ~255 on the white)."""
    w, h = logo.size
    px = logo.load()
    outer = bytearray(w * h)
    queue = deque([(x, y) for x in range(w) for y in (0, h - 1)] + [(x, y) for y in range(h) for x in (0, w - 1)])
    while queue:
        x, y = queue.popleft()
        i = y * w + x
        if outer[i] or px[x, y][1] >= 200:
            continue
        outer[i] = 1
        queue.extend((nx, ny) for nx, ny in ((x + 1, y), (x - 1, y), (x, y + 1), (x, y - 1))
                     if 0 <= nx < w and 0 <= ny < h and not outer[ny * w + nx])
    # the biggest remaining piece is the cloud; the white sparkles outside it go
    seen, best = bytearray(w * h), []
    for sy in range(h):
        for sx in range(w):
            if outer[sy * w + sx] or seen[sy * w + sx]:
                continue
            comp, queue = [], deque([(sx, sy)])
            seen[sy * w + sx] = 1
            while queue:
                x, y = queue.popleft()
                comp.append((x, y))
                for nx, ny in ((x + 1, y), (x - 1, y), (x, y + 1), (x, y - 1)):
                    j = ny * w + nx
                    if 0 <= nx < w and 0 <= ny < h and not outer[j] and not seen[j]:
                        seen[j] = 1
                        queue.append((nx, ny))
            if len(comp) > len(best):
                best = comp
    keep = bytearray(w * h)
    for x, y in best:
        keep[y * w + x] = 1
    out = Image.new("RGBA", (w, h), (0, 0, 0, 0))
    op = out.load()
    for y in range(h):
        for x in range(w):
            i = y * w + x
            if keep[i]:
                op[x, y] = px[x, y]
            elif outer[i] and any(0 <= x + dx < w and 0 <= y + dy < h and keep[(y + dy) * w + x + dx]
                                  for dx in range(-2, 3) for dy in range(-2, 3)):
                # the soft rim: white, as opaque as it already was white
                op[x, y] = (255, 255, 255, max(0, min(255, (px[x, y][1] - 60) * 255 // 195)))
    return out.crop(out.getbbox())


def fit(image, size, pad):
    canvas = Image.new("RGBA", (size, size), (0, 0, 0, 0))
    c = image.copy()
    c.thumbnail((size - 2 * pad, size - 2 * pad), Image.LANCZOS)
    canvas.paste(c, ((size - c.width) // 2, (size - c.height) // 2), c)
    return canvas


def main():
    app = Image.new("RGBA", (1024, 1024), (0, 0, 0, 0))
    body = rounded(824, 185)
    app.paste(body, (100, 100), body)
    app.save(os.path.join(ROOT, "cmd/goonsesh/appicon.png"))

    fit(cloud(), 44, 1).save(os.path.join(ROOT, "cmd/goonsesh/tray.png"))

    tab = rounded(256, 58)
    tab.save(os.path.join(ROOT, "internal/goonsesh/setupui/icon.png"))
    public = os.path.join(ROOT, "ui/v2.5/public")
    tab.save(os.path.join(public, "favicon.png"))
    tab.save(os.path.join(public, "goonsesh_icon.png"))
    tab.save(os.path.join(public, "favicon.ico"), sizes=[(16, 16), (24, 24), (32, 32), (48, 48), (64, 64), (256, 256)])
    rounded(512, 116).save(os.path.join(public, "apple-touch-icon.png"))
    print("icons written")


if __name__ == "__main__":
    main()
