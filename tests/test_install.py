"""Skill placement: one copy in ~/.agents/skills, symlinks for Claude Code and agy."""

import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from herd import install  # noqa: E402


def write_skill(folder, name):
    os.makedirs(folder)
    with open(os.path.join(folder, "SKILL.md"), "w", encoding="utf-8") as handle:
        handle.write(f"---\nname: {name}\ndescription: x\n---\n")


class SkillLinks(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.saved = install.SKILL_HOME
        install.SKILL_HOME = os.path.join(self.root, "agents", "herd")
        write_skill(install.SKILL_HOME, "herd")

    def tearDown(self):
        install.SKILL_HOME = self.saved

    def test_an_old_copy_becomes_a_link(self):
        folder = os.path.join(self.root, "claude", "herd")
        write_skill(folder, "herd")
        self.assertFalse(install.skill_link_ok(folder))
        install.link_skill(folder)
        self.assertTrue(install.skill_link_ok(folder))

    def test_a_foreign_folder_is_left_alone(self):
        folder = os.path.join(self.root, "claude", "herd")
        write_skill(folder, "something-else")
        with self.assertRaises(RuntimeError):
            install.link_skill(folder)
        self.assertTrue(os.path.isdir(folder) and not os.path.islink(folder))


if __name__ == "__main__":
    unittest.main()
