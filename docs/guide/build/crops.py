"""Crops the guide screenshots for the slide deck: drops the menu, keeps the part each slide talks about.
python3 docs/guide/build/crops.py  ->  docs/guide/build/crops/*.jpg"""
import os
from PIL import Image
here = os.path.dirname(os.path.abspath(__file__))
shots = os.path.join(here, "..", "shots")
out = os.path.join(here, "crops")
os.makedirs(out, exist_ok=True)
# name: (shot, left, top, right, bottom)  in 1440-wide screenshot pixels
CROPS = {
    "vm": ("vm", 270, 70, 1425, 930),
    "impact": ("impact", 270, 70, 1425, 760),
    "lun": ("lun", 270, 70, 1425, 900),
    "switch": ("switch", 270, 70, 1425, 1050),
    "host": ("host", 270, 70, 1425, 1050),
    "capacity": ("capacity", 270, 70, 1425, 1000),
    "reclaim": ("reclaim", 270, 70, 1425, 1000),
    "home": ("home", 270, 70, 1425, 1080),
    "vms": ("vms", 270, 70, 1425, 900),
    "ask": ("ask", 270, 70, 1425, 700),
    "fabric": ("fabric", 270, 70, 1425, 900),
    "fi": ("fi", 270, 70, 1425, 1050),
    "fabric-map": ("fabric-map", 270, 70, 1425, 950),
}
for name, (shot, l, t, r, b) in CROPS.items():
    im = Image.open(os.path.join(shots, shot + ".jpg"))
    b = min(b, im.height)
    im.crop((l, t, r, b)).save(os.path.join(out, name + ".jpg"), quality=88)
    print(name, r - l, b - t)
