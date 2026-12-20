#!/usr/bin/env python3
"""Render HackMe Inno Setup wizard bitmaps from the product mark."""

from __future__ import annotations

import os
from pathlib import Path

from PIL import Image, ImageDraw, ImageFilter, ImageFont

ROOT = Path(__file__).resolve().parent
LOGO = ROOT / "hackme.png"

CYAN = (92, 232, 255)
MINT = (126, 255, 186)
INK = (5, 12, 18)
WHITE = (246, 251, 253)
MUTED = (176, 206, 216)
CARD = (7, 18, 28)
LINE = (36, 78, 94)


def font_candidates() -> dict[str, list[Path]]:
    extra = Path(os.environ.get("HACKME_INSTALLER_FONT_DIR", "/tmp/hackme-installer-fonts"))
    return {
        "display": [
            extra / "SpaceGrotesk-Bold-static.ttf",
            Path("/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf"),
        ],
        "semibold": [
            extra / "IBMPlexSans-SemiBold.ttf",
            Path("/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf"),
        ],
        "regular": [
            extra / "IBMPlexSans-Regular.ttf",
            Path("/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"),
        ],
    }


def load_font(kind: str, size: int) -> ImageFont.FreeTypeFont:
    for path in font_candidates()[kind]:
        if path.is_file():
            return ImageFont.truetype(str(path), size)
    return ImageFont.load_default()


def logo_mark(size: int) -> Image.Image:
    src = Image.open(LOGO).convert("RGBA")
    cropped = src.crop((62, 18, 958, 1003))
    return cropped.resize((size, size), Image.Resampling.LANCZOS)


def vertical_gradient(size: tuple[int, int], top: tuple[int, int, int], bottom: tuple[int, int, int]) -> Image.Image:
    w, h = size
    img = Image.new("RGB", size, top)
    px = img.load()
    for y in range(h):
        t = y / max(h - 1, 1)
        color = tuple(int(top[i] + (bottom[i] - top[i]) * t) for i in range(3))
        for x in range(w):
            px[x, y] = color
    return img


def center_text(draw: ImageDraw.ImageDraw, text: str, y: int, font: ImageFont.ImageFont, fill, width: int) -> None:
    bbox = draw.textbbox((0, 0), text, font=font)
    tw = bbox[2] - bbox[0]
    draw.text(((width - tw) / 2, y), text, font=font, fill=fill)


def render_side() -> Image.Image:
    # Drawn large so the welcome rail stays readable after Inno scales it.
    w, h = 720, 1360
    img = vertical_gradient((w, h), (7, 18, 28), (2, 7, 12)).convert("RGBA")

    glow = Image.new("RGBA", (w, h), (0, 0, 0, 0))
    gd = ImageDraw.Draw(glow)
    gd.ellipse((-40, -80, 760, 560), fill=(56, 206, 236, 52))
    gd.ellipse((220, 1040, 780, 1500), fill=(48, 196, 150, 28))
    img = Image.alpha_composite(img, glow.filter(ImageFilter.GaussianBlur(64)))

    shade = Image.new("RGBA", (w, h), (0, 0, 0, 0))
    sd = ImageDraw.Draw(shade)
    sd.rectangle((0, 0, 10, h), fill=(0, 0, 0, 40))
    sd.rectangle((w - 8, 0, w, h), fill=(0, 0, 0, 70))
    img = Image.alpha_composite(img, shade)

    mark = logo_mark(328)
    img.paste(mark, ((w - mark.width) // 2, 86), mark)

    draw = ImageDraw.Draw(img)
    center_text(draw, "HackMe", 444, load_font("display", 84), WHITE, w)
    center_text(draw, "Miner and Orders", 548, load_font("regular", 30), CYAN, w)

    draw.line((168, 616, w - 168, 616), fill=LINE, width=2)

    rows = (
        (664, CYAN, "MINER", "Public pool hashing"),
        (820, MINT, "ORDERS", "Dig and Hunt campaigns"),
    )
    title_font = load_font("semibold", 32)
    hint_font = load_font("regular", 26)
    for y, accent, title, hint in rows:
        draw.rounded_rectangle((56, y, w - 56, y + 128), radius=20, fill=CARD, outline=LINE, width=2)
        draw.rounded_rectangle((56, y + 18, 68, y + 110), radius=6, fill=accent)
        draw.text((96, y + 28), title, font=title_font, fill=WHITE)
        draw.text((96, y + 74), hint, font=hint_font, fill=MUTED)

    center_text(draw, "hackme.tech", 1244, load_font("semibold", 28), CYAN, w)
    return img.convert("RGB")


def render_small() -> Image.Image:
    size = 192
    img = vertical_gradient((size, size), (8, 20, 30), (3, 8, 14))
    mark = logo_mark(168)
    img.paste(mark, ((size - mark.width) // 2, (size - mark.height) // 2), mark)
    return img


def render_header() -> Image.Image:
    w, h = 500, 60
    img = Image.new("RGB", (w, h), (8, 16, 24))
    mark = logo_mark(44)
    img.paste(mark, (10, 8), mark)
    draw = ImageDraw.Draw(img)
    draw.text((66, 14), "HackMe Setup", font=load_font("semibold", 26), fill=WHITE)
    return img


def main() -> None:
    render_side().save(ROOT / "wizard-side.bmp", format="BMP")
    render_small().save(ROOT / "wizard-small.bmp", format="BMP")
    render_header().save(ROOT / "wizard-header.bmp", format="BMP")
    print(f"wrote wizard bitmaps in {ROOT}")


if __name__ == "__main__":
    main()
