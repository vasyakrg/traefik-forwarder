#!/usr/bin/env python3
"""Собирает фавикон админки из docs/img/icon.webp.

На исходнике белый знак лежит на сине-сером градиенте, а вокруг него много
пустого фона — для фавикона это нечитаемо. Скрипт:

  * выделяет знак по яркости (он почти белый, фон — нет);
  * восстанавливает по фону линейный градиент (фон исходника — плоскость);
  * укладывает знак крупнее в круглый градиентный значок с прозрачными углами;
  * для 16 px заливает силуэт: тонкий контур на таком размере исчезает.

Результат: internal/ui/assets/favicon.ico (16, 32, 48, 64, 128, 256) и
internal/ui/assets/apple-touch-icon.png (180 px, квадрат — iOS скругляет сам).

Запуск: python3 scripts/favicon.py  (нужны Pillow и numpy)
"""

import struct
from pathlib import Path

import numpy as np
from PIL import Image, ImageDraw

ROOT = Path(__file__).resolve().parent.parent
SRC = ROOT / "docs/img/icon.webp"
ASSETS = ROOT / "internal/ui/assets"
SS = 2  # суперсэмплинг: рисуем крупнее и уменьшаем — сглаживает край круга
MASTER = 1024
MARK_HEIGHT = 0.62  # доля диаметра, которую занимает знак
THRESHOLD, SOFT = 190.0, 40.0  # порог «белизны» знака и мягкий край
ICO_SIZES = (16, 32, 48, 64, 128, 256)


def load():
    return np.asarray(Image.open(SRC).convert("RGB")).astype(np.float32)


def mark_alpha(rgb):
    """Белая заливка знака; мягкий край сохраняет антиалиасинг исходника."""
    alpha = np.clip((rgb.min(axis=2) - THRESHOLD) / SOFT, 0.0, 1.0)
    ys, xs = np.nonzero(alpha > 0.5)
    box = (xs.min(), ys.min(), xs.max() + 1, ys.max() + 1)
    return alpha, box


def fill_holes(alpha):
    """Заливает внутренние полости знака (просвет между контуром и play)."""
    pad = 4  # рамка фона: bbox знака примыкает к краю, флудфилл стартует снаружи
    solid = alpha > 0.5
    plane = np.pad(np.where(solid, 0, 255).astype(np.uint8), pad, constant_values=255)
    # Floodfill в Pillow работает по RGB, на режиме L он молча ничего не делает.
    img = Image.fromarray(np.repeat(plane[:, :, None], 3, axis=2), "RGB")
    ImageDraw.floodfill(img, (0, 0), (128, 128, 128), thresh=10)
    holes = np.asarray(img)[pad:-pad, pad:-pad, 0] == 255
    return np.clip(alpha + holes.astype(np.float32), 0.0, 1.0)


def background(rgb, alpha):
    """Плоскость color = a*x + b*y + c по фону: градиент исходника линейный."""
    ys, xs = np.nonzero(alpha < 0.1)
    A = np.stack([xs[::8], ys[::8], np.ones(len(xs[::8]))], axis=1).astype(np.float64)
    yy, xx = np.mgrid[0 : rgb.shape[0], 0 : rgb.shape[1]]
    out = np.empty_like(rgb)
    for ch in range(3):
        coef, *_ = np.linalg.lstsq(A, rgb[ys[::8], xs[::8], ch].astype(np.float64), rcond=None)
        out[:, :, ch] = coef[0] * xx + coef[1] * yy + coef[2]
    return np.clip(out, 0, 255)


def rounded_mask(size):
    yy, xx = np.mgrid[0:size, 0:size]
    c = (size - 1) / 2.0
    return np.clip(size / 2.0 - np.hypot(xx - c, yy - c), 0.0, 1.0)


def icon(rgb, alpha, box, size, mark_height=MARK_HEIGHT):
    """Градиентный круг + белый знак, вписанный по высоте с полями."""
    bg = Image.fromarray(background(rgb, alpha).astype(np.uint8)).resize((size, size), Image.LANCZOS)
    x0, y0, x1, y1 = box
    mh = int(round(size * mark_height))
    mw = int(round(mh * (x1 - x0) / (y1 - y0)))
    mask = Image.fromarray((alpha * 255).astype(np.uint8)).crop((x0, y0, x1, y1))
    mark = Image.new("RGBA", (mw, mh), (255, 255, 255, 0))
    mark.putalpha(mask.resize((mw, mh), Image.LANCZOS))

    canvas = Image.new("RGBA", (size, size), (0, 0, 0, 0))
    canvas.paste(bg, (0, 0), Image.fromarray((rounded_mask(size) * 255).astype(np.uint8)))
    canvas.paste(mark, ((size - mw) // 2, (size - mh) // 2), mark)
    return canvas


def write_ico(path, images):
    """ICO с PNG-payload: так каждый размер можно нарисовать по-своему."""
    payload = []
    for size, im in images:
        from io import BytesIO

        buf = BytesIO()
        im.save(buf, format="PNG", optimize=True)
        payload.append((size, buf.getvalue()))
    header = struct.pack("<HHH", 0, 1, len(payload))
    offset = len(header) + 16 * len(payload)
    entries = b""
    for size, data in payload:
        side = 0 if size >= 256 else size
        entries += struct.pack("<BBBBHHII", side, side, 0, 0, 1, 32, len(data), offset)
        offset += len(data)
    path.write_bytes(header + entries + b"".join(data for _, data in payload))


def main():
    rgb = load()
    alpha, box = mark_alpha(rgb)
    big = icon(rgb, alpha, box, MASTER * SS)
    big = big.resize((MASTER, MASTER), Image.LANCZOS)

    images = []
    for size in ICO_SIZES:
        if size == 16:
            small = icon(rgb, fill_holes(alpha), box, 16 * 8, mark_height=0.68)
            images.append((size, small.resize((16, 16), Image.LANCZOS)))
        else:
            images.append((size, big.resize((size, size), Image.LANCZOS)))

    ASSETS.mkdir(parents=True, exist_ok=True)
    write_ico(ASSETS / "favicon.ico", images)
    icon(rgb, alpha, box, 180 * SS).resize((180, 180), Image.LANCZOS).save(
        ASSETS / "apple-touch-icon.png", optimize=True
    )
    print("favicon.ico:", ", ".join(str(s) for s in ICO_SIZES), "и apple-touch-icon.png")


if __name__ == "__main__":
    main()