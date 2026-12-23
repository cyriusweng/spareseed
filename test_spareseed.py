"""Regression checks for the selection rules and the settings bootstrap, which are easy to break silently."""

import base64
import os
import unittest

import qbt
import swarm


def make_torrent(index, size_gb, seeders, leechers, **overrides):
    torrent = {
        "hash": f"{index:040x}",
        "name": f"torrent-{index}",
        "size_gb": size_gb,
        "seeders": seeders,
        "leechers": leechers,
        "magnet": f"magnet:?xt=urn:btih:{index:040x}",
        "obsolete": False,
    }
    torrent.update(overrides)
    return torrent


class ParseRowsTest(unittest.TestCase):
    def header(self):
        return ",".join(swarm.REQUIRED_COLUMNS) + "\n"

    def good_row(self):
        return "a" * 40 + ",name,12.5,2,3,magnet:?xt=urn:btih:" + "a" * 40 + ",False"

    def test_drops_broken_rows_and_keeps_good_ones(self):
        bad_size = "b" * 40 + ",name,abc,2,3,magnet:?xt=urn:btih:" + "b" * 40 + ",False"
        bad_magnet = "c" * 40 + ",name,1.0,2,3,https://example.org/x,False"
        rows = [self.good_row()] * swarm.MIN_ROWS + [bad_size, bad_magnet] * 600
        torrents, dropped = swarm.parse_rows(self.header() + "\n".join(rows) + "\n")
        self.assertEqual(dropped, 1200)
        self.assertEqual(len(torrents), swarm.MIN_ROWS)
        self.assertEqual(torrents[0]["size_gb"], 12.5)

    def test_fails_when_a_column_is_missing(self):
        with self.assertRaises(ValueError):
            swarm.parse_rows("btih,display_name\n" + "x,y\n")

    def test_fails_when_the_source_shrank(self):
        with self.assertRaises(ValueError):
            swarm.parse_rows(self.header() + self.good_row() + "\n")


class CandidateTest(unittest.TestCase):
    def test_follows_the_rules(self):
        self.assertTrue(swarm.is_candidate(make_torrent(1, 50.0, 2, 5)))
        self.assertFalse(swarm.is_candidate(make_torrent(2, 50.0, 0, 5)), "dead torrent")
        self.assertFalse(swarm.is_candidate(make_torrent(3, 50.0, 6, 5)), "already healthy")
        self.assertFalse(swarm.is_candidate(make_torrent(4, 50.0, 1, 11)), "one seeder facing a crowd")
        self.assertTrue(swarm.is_candidate(make_torrent(5, 2.0, 1, 11)), "small torrents get more slack")
        self.assertFalse(swarm.is_candidate(make_torrent(6, 50.0, 2, 5, obsolete=True)))


class ChooseTest(unittest.TestCase):
    def setUp(self):
        self.torrents = [make_torrent(index, round(index / 10, 1), 2, 1) for index in range(1, 400)]
        self.torrents.append(make_torrent(900, 30.0, 0, 0))  # dead: never chosen
        self.torrents.append(make_torrent(901, 30.0, 2, 40))  # crowded: never chosen

    def test_budget_and_rules_hold_in_every_mode(self):
        for mode in swarm.MODES:
            with self.subTest(mode=mode):
                chosen, used = swarm.choose(self.torrents, 50, mode, seed=1)
                hashes = [t["hash"] for t in chosen]
                self.assertLessEqual(used, 50)
                self.assertAlmostEqual(used, sum(t["size_gb"] for t in chosen))
                self.assertEqual(len(hashes), len(set(hashes)), "a torrent was chosen twice")
                self.assertNotIn(make_torrent(900, 30.0, 0, 0)["hash"], hashes)
                self.assertNotIn(make_torrent(901, 30.0, 2, 40)["hash"], hashes)

    def test_small_covers_more_torrents_than_big(self):
        small, _ = swarm.choose(self.torrents, 50, "small", seed=1)
        big, used_big = swarm.choose(self.torrents, 50, "big", seed=1)
        self.assertGreater(len(small), len(big))
        self.assertGreater(max(t["size_gb"] for t in big), max(t["size_gb"] for t in small))
        self.assertGreater(used_big, 0)

    def test_same_seed_same_plan_and_other_seed_other_plan(self):
        first, _ = swarm.choose(self.torrents, 50, "small", seed=7)
        again, _ = swarm.choose(self.torrents, 50, "small", seed=7)
        other, _ = swarm.choose(self.torrents, 50, "small", seed=8)
        self.assertEqual([t["hash"] for t in first], [t["hash"] for t in again])
        self.assertNotEqual([t["hash"] for t in first], [t["hash"] for t in other])

    def test_exclude_and_bad_mode(self):
        chosen, _ = swarm.choose(self.torrents, 50, "small", seed=1)
        hashes = {t["hash"] for t in chosen}
        next_round, _ = swarm.choose(self.torrents, 50, "small", seed=1, exclude=hashes)
        self.assertFalse(hashes & {t["hash"] for t in next_round})
        with self.assertRaises(ValueError):
            swarm.choose(self.torrents, 50, "sideways")


class PasswordTest(unittest.TestCase):
    def test_hash_has_qbittorrents_shape(self):
        salt = bytes(range(16))
        stored = qbt.password_hash("hunter2", salt)
        salt_b64, key_b64 = stored.split(":")
        self.assertEqual(base64.b64decode(salt_b64), salt)
        self.assertEqual(len(base64.b64decode(key_b64)), 64)
        self.assertEqual(qbt.password_hash("hunter2", salt), stored, "same inputs give the same hash")
        self.assertNotEqual(qbt.password_hash("hunter3", salt), stored)

    def test_generated_passwords_use_the_client_alphabet(self):
        for _ in range(20):
            password = qbt.generate_password()
            self.assertEqual(len(password), 20)
            self.assertTrue(set(password) <= set(qbt.PASSWORD_ALPHABET))


class SettingsFileTest(unittest.TestCase):
    def test_fresh_file_holds_only_our_block(self):
        text = qbt.merge_settings("", 7474, "salt:hash")
        self.assertEqual(text.splitlines(), ["[WebUI]", "Address=127.0.0.1", "Enabled=true",
                                             "LocalHostAuth=false", "Port=7474", 'Password_PBKDF2="salt:hash"'])

    def test_existing_keys_are_replaced_wherever_they_sit_and_the_rest_survives(self):
        old = ("WebUI\\Enabled=true\nWebUI\\Port=8080\n\n[BitTorrent]\nSession\\Port=6881\n\n"
               "[WebUI]\nEnabled=false\nPort=9090\nHTTPS\\Enabled=true\n\n[LegalNotice]\nAccepted=true\n")
        text = qbt.merge_settings(old, 7474, "salt:hash")
        self.assertEqual(text, "[BitTorrent]\nSession\\Port=6881\n\n"
                               "[WebUI]\nAddress=127.0.0.1\nEnabled=true\nLocalHostAuth=false\nPort=7474\n"
                               'Password_PBKDF2="salt:hash"\nHTTPS\\Enabled=true\n\n'
                               "[LegalNotice]\nAccepted=true\n")
        self.assertEqual(text.count("[WebUI]"), 1, "one WebUI heading, so no duplicate sections")

    def test_finds_the_stored_hash_in_both_layouts(self):
        self.assertEqual(qbt.find_stored_hash('WebUI\\Password_PBKDF2="a:b"\n'), "a:b")
        self.assertEqual(qbt.find_stored_hash('[WebUI]\nEnabled=true\nPassword_PBKDF2="c:d"\n'), "c:d")
        self.assertIsNone(qbt.find_stored_hash("[WebUI]\nEnabled=true\n"))
        self.assertIsNone(qbt.find_stored_hash(""))


class ConfigPathTest(unittest.TestCase):
    def test_settings_file_per_platform(self):
        self.assertTrue(qbt.config_path(platform="win32").endswith(os.path.join("qBittorrent", "qBittorrent.ini")))
        self.assertTrue(qbt.config_path(platform="darwin").endswith(os.path.join("qBittorrent", "qBittorrent.ini")))
        self.assertTrue(qbt.config_path(platform="linux").endswith(os.path.join("qBittorrent", "qBittorrent.conf")))

    def test_custom_profile(self):
        self.assertEqual(qbt.config_path("/p", platform="linux"), os.path.join("/p", "qBittorrent", "config", "qBittorrent.conf"))
        self.assertEqual(qbt.config_path("/p", platform="darwin"), os.path.join("/p", "qBittorrent", "config", "qBittorrent.ini"))

    def test_running_needs_a_live_lock_file(self):
        self.assertFalse(qbt.is_running("/nonexistent-folder/qBittorrent.conf"))


if __name__ == "__main__":
    unittest.main()
