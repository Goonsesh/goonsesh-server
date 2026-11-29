"""app icon PNG -> Windows .ico with the sizes Explorer, the taskbar and the title bar ask for."""
import sys

from PIL import Image

source, target = sys.argv[1], sys.argv[2]
Image.open(source).convert("RGBA").save(
    target, sizes=[(16, 16), (20, 20), (24, 24), (32, 32), (40, 40), (48, 48), (64, 64), (128, 128), (256, 256)])
