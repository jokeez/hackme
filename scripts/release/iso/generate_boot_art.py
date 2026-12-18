#!/usr/bin/env python3
"""Generate the HackMe OS boot splash: inner mark, side loading ring, no grid."""
from __future__ import annotations

import math
import os
from pathlib import Path

from PIL import Image, ImageDraw, ImageFilter, ImageFont

ROOT = Path(__file__).resolve().parent
REPO = ROOT.parents[2]
PLY = ROOT / "assets" / "plymouth"
GRUB = ROOT / "assets" / "grub"
FONTS = ROOT / "assets" / "fonts"
LOGO_SRC = REPO / "web" / "site" / "assets" / "logo-hex.png"
ORBITRON = FONTS / "Orbitron-Variable.ttf"
VOID = (3, 3, 6, 255)
NEON = (0, 209, 255, 255)
TRACK = (22, 58, 74, 255)
MUTED = (132, 156, 176, 255)

SPLASH_W = 1280
SPLASH_H = 800
LOGO_SIZE = 206
RING_R = 186
RING_W = 7
RING_PAD = 22
GAP = 54
FRAMES = 48
RING_SIZE = RING_R * 2 + RING_PAD * 2

# Filled by compose_splash so Plymouth can place the live ring.
LAYOUT = {"cx": 430, "cy": 400, "ring": RING_SIZE}


def font(size: int, bold: bool = False) -> ImageFont.FreeTypeFont | ImageFont.ImageFont:
    if bold and ORBITRON.is_file():
        face = ImageFont.truetype(str(ORBITRON), size)
        try:
            face.set_variation_by_axes([700])
        except (AttributeError, OSError, ValueError):
            pass
        return face
    candidates = [
        "/usr/share/fonts/truetype/jetbrains-mono/JetBrainsMono-Medium.ttf",
        "/usr/share/fonts/truetype/jetbrains-mono/JetBrainsMono-Regular.ttf",
        "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
    ]
    for path in candidates:
        if os.path.exists(path):
            return ImageFont.truetype(path, size)
    return ImageFont.load_default()


def glow(base: Image.Image, color: tuple[int, int, int, int], box: tuple[int, int, int, int], radius: int) -> None:
    layer = Image.new("RGBA", base.size, (0, 0, 0, 0))
    ImageDraw.Draw(layer).ellipse(box, fill=color)
    base.alpha_composite(layer.filter(ImageFilter.GaussianBlur(radius)))


def vignette(img: Image.Image) -> None:
    w, h = img.size
    small = Image.new("L", (64, 40), 0)
    px = small.load()
    for y in range(40):
        for x in range(64):
            d = math.hypot((x - 31.5) / 31.5, (y - 19.5) / 19.5)
            px[x, y] = int(max(0, min(140, (d - 0.55) * 160)))
    shade = Image.new("RGBA", (w, h), (0, 0, 0, 0))
    shade.putalpha(small.resize((w, h), Image.Resampling.BICUBIC))
    img.alpha_composite(shade)


def inner_logo() -> Image.Image:
    """Official mark without the outer diamond plate."""
    src = Image.open(LOGO_SRC).convert("RGBA")
    px = src.load()
    w, h = src.size
    mark = Image.new("RGBA", (w, h), (0, 0, 0, 0))
    mp = mark.load()
    cyan_rows: list[int] = []
    for y in range(h):
        strong = 0
        for x in range(w):
            r, g, b, a = px[x, y]
            if a < 40:
                continue
            cyan = b > 80 and g > 55 and b > r + 20
            white = r > 190 and g > 190 and b > 190
            halo = b > 45 and g > 35 and b > r + 8 and (g + b) > 90
            if cyan or white or halo:
                mp[x, y] = (r, g, b, a)
            if a > 120 and b > 100 and g > 80 and b > r + 30:
                strong += 1
        if strong:
            cyan_rows.append(y)
    top = max(0, cyan_rows[0] - 8)
    bot = min(h, cyan_rows[-1] + 9)
    for y in range(h):
        if y < top or y >= bot:
            for x in range(w):
                mp[x, y] = (0, 0, 0, 0)
    return mark.crop(mark.getbbox())


def logo_sized(size: int) -> Image.Image:
    logo = inner_logo()
    logo.thumbnail((size, size), Image.Resampling.LANCZOS)
    return logo


def background(width: int, height: int, cx: int, cy: int) -> Image.Image:
    img = Image.new("RGBA", (width, height), VOID)
    glow(img, (0, 209, 255, 34), (cx - 280, cy - 240, cx + 280, cy + 240), 78)
    glow(img, (0, 90, 130, 22), (cx - 520, cy - 180, cx + 180, cy + 180), 110)
    vignette(img)
    return img


def _cap(draw: ImageDraw.ImageDraw, cx: float, cy: float, radius: float, angle: float, fill: tuple[int, int, int, int], width: float) -> None:
    rad = math.radians(angle)
    x = cx + radius * math.cos(rad)
    y = cy + radius * math.sin(rad)
    cap = width / 2
    draw.ellipse((x - cap, y - cap, x + cap, y + cap), fill=fill)


def ring_frame(progress: float) -> Image.Image:
    img = Image.new("RGBA", (RING_SIZE, RING_SIZE), (0, 0, 0, 0))
    inset = RING_PAD
    box = (inset, inset, RING_SIZE - inset - 1, RING_SIZE - inset - 1)
    radius = (RING_SIZE - 2 * inset) / 2
    cx = cy = RING_SIZE / 2
    draw = ImageDraw.Draw(img)
    draw.arc(box, 0, 360, fill=TRACK, width=RING_W)
    shown = max(0.0, min(1.0, progress))
    if shown <= 0.001:
        return img
    start = -90
    end = start + 360 * shown
    glow_layer = Image.new("RGBA", img.size, (0, 0, 0, 0))
    glow_draw = ImageDraw.Draw(glow_layer)
    glow_draw.arc(box, start, end, fill=(0, 209, 255, 150), width=RING_W + 8)
    _cap(glow_draw, cx, cy, radius, start, (0, 209, 255, 150), RING_W + 8)
    _cap(glow_draw, cx, cy, radius, end, (0, 209, 255, 150), RING_W + 8)
    img.alpha_composite(glow_layer.filter(ImageFilter.GaussianBlur(6)))
    draw.arc(box, start, end, fill=NEON, width=RING_W)
    _cap(draw, cx, cy, radius, start, NEON, RING_W)
    _cap(draw, cx, cy, radius, end, NEON, RING_W)
    return img


def title_width(text: str, size: int) -> int:
    probe = ImageDraw.Draw(Image.new("RGBA", (8, 8)))
    box = probe.textbbox((0, 0), text, font=font(size, bold=True))
    return box[2] - box[0]


def compose_splash(caption: str = "STARTING") -> Image.Image:
    title = font(52, bold=True)
    caption_font = font(15)
    title_w = title_width("HACKME", 52)
    lock_w = RING_SIZE + GAP + max(title_w, 168)
    left = (SPLASH_W - lock_w) // 2
    cx = left + RING_SIZE // 2
    cy = SPLASH_H // 2
    LAYOUT.update({"cx": cx, "cy": cy, "ring": RING_SIZE})
    img = background(SPLASH_W, SPLASH_H, cx, cy)
    mark = logo_sized(LOGO_SIZE)
    img.alpha_composite(mark, (cx - mark.size[0] // 2, cy - mark.size[1] // 2))
    track = ring_frame(0)
    img.alpha_composite(track, (cx - track.size[0] // 2, cy - track.size[1] // 2))
    draw = ImageDraw.Draw(img)
    text_x = left + RING_SIZE + GAP
    draw.text((text_x, cy - 10), "HACKME", font=title, fill=NEON, anchor="lm")
    if caption:
        draw.text((text_x + 2, cy + 36), caption, font=caption_font, fill=MUTED, anchor="lm")
    return img


def compose_grub() -> Image.Image:
    img = background(1920, 1080, 960, 250)
    mark = logo_sized(168)
    img.alpha_composite(mark, ((1920 - mark.size[0]) // 2, 132))
    draw = ImageDraw.Draw(img)
    draw.text((960, 338), "HACKME", font=font(42, bold=True), fill=NEON, anchor="mm")
    return img


def preview(progress: float, caption: str, dest: Path) -> None:
    img = compose_splash(caption)
    ring = ring_frame(progress)
    img.alpha_composite(ring, (LAYOUT["cx"] - ring.size[0] // 2, LAYOUT["cy"] - ring.size[1] // 2))
    img.convert("RGB").save(dest)


def main() -> None:
    if not LOGO_SRC.is_file():
        raise SystemExit(f"missing official logo: {LOGO_SRC}")
    PLY.mkdir(parents=True, exist_ok=True)
    GRUB.mkdir(parents=True, exist_ok=True)
    for old in PLY.glob("ring-*.png"):
        old.unlink()
    compose_splash("STARTING").convert("RGB").save(PLY / "splash.png")
    compose_splash("SHUTTING DOWN").convert("RGB").save(PLY / "splash-off.png")
    compose_grub().convert("RGB").save(GRUB / "background.png")
    compose_grub().convert("RGB").save(PLY / "background.png")
    logo_sized(168).save(GRUB / "logo.png")
    logo_sized(LOGO_SIZE).save(PLY / "logo.png")
    for i in range(FRAMES + 1):
        ring_frame(i / FRAMES).save(PLY / f"ring-{i:02d}.png")
    preview(0.62, "STARTING", Path("/tmp/hackme-boot-ideal.png"))
    preview(0.28, "SHUTTING DOWN", Path("/tmp/hackme-boot-ideal-off.png"))
    print(f"layout cx={LAYOUT['cx']} cy={LAYOUT['cy']} ring={LAYOUT['ring']}")
    print(f"wrote boot art under {PLY} and {GRUB}")


if __name__ == "__main__":
    main()
