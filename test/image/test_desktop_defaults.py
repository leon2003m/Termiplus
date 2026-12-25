#!/usr/bin/env python3
"""defaults.py repairs a saved XFCE panel. Runs without a desktop."""
import importlib.util
from pathlib import Path
import tempfile
import unittest
import xml.etree.ElementTree as ET

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("defaults", ROOT / "image/desktop/defaults.py")
defaults = importlib.util.module_from_spec(spec)
spec.loader.exec_module(defaults)

PANEL = """<channel name="xfce4-panel" version="1.0">
  <property name="panels" type="array"><property name="panel-2" type="empty">
    <property name="plugin-ids" type="array">
      <value type="int" value="15"/><value type="int" value="16"/>
      <value type="int" value="17"/><value type="int" value="18"/>
    </property></property></property>
  <property name="plugins" type="empty">
    <property name="plugin-15" type="string" value="launcher">
      <property name="items" type="array"><value type="string" value="1.desktop"/></property>
    </property>
    <property name="plugin-16" type="string" value="launcher">
      <property name="items" type="array"></property>
    </property>
    <property name="plugin-17" type="string" value="launcher"/>
    <property name="plugin-18" type="string" value="separator"/>
  </property>
</channel>"""


class PanelTest(unittest.TestCase):
    def test_only_empty_launchers_are_removed(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = Path(tmp)
            channels = config / "xfce4/xfconf/xfce-perchannel-xml"
            channels.mkdir(parents=True)
            panel = channels / "xfce4-panel.xml"
            panel.write_text(PANEL)
            (channels / "xfce4-keyboard-shortcuts.xml").write_text(
                '<channel name="xfce4-keyboard-shortcuts" version="1.0"/>')
            defaults.defaults(config)
            root = ET.parse(panel).getroot()
            ids = [v.get("value") for v in root.findall(".//property[@name='plugin-ids']/value")]
            plugins = [p.get("name") for p in root.findall("./property[@name='plugins']/property")]
            self.assertEqual(ids, ["15", "18"])
            self.assertEqual(plugins, ["plugin-15", "plugin-18"])


if __name__ == "__main__":
    unittest.main()
