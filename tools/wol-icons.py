#!/usr/bin/env python3
"""Baut web/static/wol-icons.svg: Symbole für das Wake-on-LAN-Widget.

Geräteformen von Tabler Icons (MIT, https://tabler.io/icons), Herstellerlogos
von Simple Icons (CC0, https://simpleicons.org). Alle Pfade laufen mit
currentColor, passen sich also der Textfarbe an. Einmalig ausführen:
    ./tools/wol-icons.py
"""
import re
import urllib.request

TABLER = "https://cdn.jsdelivr.net/npm/@tabler/icons@3.36.0/icons/outline/{}.svg"
EINFACH = "https://cdn.simpleicons.org/{}"

# Sprite-Name -> (Quelle, Form)
ICONS = [
    ("desktop",      "tabler:device-desktop"),
    ("laptop",       "tabler:device-laptop"),
    ("smartphone",   "tabler:device-mobile"),
    ("tablet",       "tabler:device-tablet"),
    ("nas",          "tabler:server"),
    ("tv",           "tabler:device-tv"),
    ("router",       "tabler:router"),
    ("drucker",      "tabler:printer"),
    ("lautsprecher", "tabler:volume"),
    ("vm",           "tabler:box-multiple"),
    ("unbekannt",    "tabler:help-circle"),
    ("raspberrypi",  "einfach:raspberrypi"),
    ("apple",        "einfach:apple"),
    ("samsung",      "einfach:samsung"),
    ("google",       "einfach:google"),
    ("avm",          "einfach:avm"),
    ("linux",        "einfach:linux"),
    
    ("docker",       "einfach:docker"),
    ("synology",     "einfach:synology"),
    ("qnap",         "einfach:qnap"),
    ("homeassistant", "einfach:homeassistant"),
    ("esphome",      "einfach:esphome"),
]


def inhalt(quelle: str) -> str:
    """Rumpf der Quelle als Sprite-Inhalt (ohne das äußere <svg>)."""
    art, namen = quelle.split(":")
    url = TABLER.format(namen) if art == "tabler" else EINFACH.format(namen)
    anfrage = urllib.request.Request(url, headers={"User-Agent": "homecloud-wol-icons"})
    with urllib.request.urlopen(anfrage, timeout=30) as antwort:
        roh = antwort.read().decode()
    innen = re.search(r"<svg[^>]*>(.*)</svg>", roh, re.S).group(1)
    innen = re.sub(r"<title>.*?</title>", "", innen, flags=re.S).strip()
    innen = re.sub(r'fill="#[0-9a-fA-F]{6}"\s*', "", innen)  # Markenfarbe ablegen
    if art == "tabler":
        # Die Strichattribute der Wurzel wandern in eine Gruppe.
        innen = ('<g fill="none" stroke="currentColor" stroke-width="2" '
                 'stroke-linecap="round" stroke-linejoin="round">' + innen + "</g>")
    return innen


def main() -> None:
    teile = []
    for sprite, quelle in ICONS:
        try:
            teile.append(f'<symbol id="wol-{sprite}" viewBox="0 0 24 24">{inhalt(quelle)}</symbol>')
            print("dabei:", sprite)
        except Exception as fehler:  # ein fehlendes Logo darf nicht alles kippen
            print("übersprungen:", sprite, fehler)
    kop = ('<svg id="wol-icons" xmlns="http://www.w3.org/2000/svg" style="display:none">\n'
           "  <!-- Wake-on-LAN-Symbole. Geräteformen: Tabler Icons (MIT),\n"
           "       Herstellerlogos: Simple Icons (CC0). Erzeugt von tools/wol-icons.py. -->\n")
    with open("web/static/wol-icons.svg", "w") as f:
        f.write(kop + "".join("\n  " + t for t in teile) + "\n</svg>\n")
    print("geschrieben: web/static/wol-icons.svg")


if __name__ == "__main__":
    main()
