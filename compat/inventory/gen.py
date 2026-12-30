#!/usr/bin/env python3
"""Random inventories, host patterns and their ansible-core results, as JSON on stdout.

Usage: gen.py [count] [seed]. The connection settings are those the ssh and sudo
plugins get. Differences that onigirazu has on purpose (docs/INVENTORY_FORMATS.md)
are not generated.
"""
import json
import os
import random
import sys
import tempfile

from ansible import constants as C
from ansible.inventory.manager import InventoryManager
from ansible.parsing.dataloader import DataLoader
from ansible.playbook.play_context import PlayContext
from ansible.plugins.loader import become_loader, connection_loader, init_plugin_loader
from ansible.utils.display import Display
from ansible.vars.manager import VariableManager

COUNT = int(sys.argv[1]) if len(sys.argv) > 1 else 1000
SEED = int(sys.argv[2]) if len(sys.argv) > 2 else 1
R = random.Random(SEED)

NAMES = {
    "address": ["ansible_host"] * 3 + ["ansible_ssh_host"],
    "port": ["ansible_port"] * 3 + ["ansible_ssh_port"],
    "user": ["ansible_user"] * 3 + ["ansible_ssh_user"],
    "password": ["ansible_password"] * 2 + ["ansible_ssh_pass"],
    "key": ["ansible_ssh_private_key_file"],
    "become": ["ansible_become_password", "ansible_become_pass"],
    "tier": ["tier"],
}
OPTIONS = {
    "address": ("connection", "ssh", "host"),
    "port": ("connection", "ssh", "port"),
    "user": ("connection", "ssh", "remote_user"),
    "password": ("connection", "ssh", "password"),
    "key": ("connection", "ssh", "private_key_file"),
    "become": ("become", "sudo", "become_pass"),
}
# values of the variable "value", as written in INI
VALUES = ["5", "-3", "0", "1.5", "0755", "True", "False", "None", "true", "yes", "null", "text",
          "[1, 'a']", "[]", "(1, 2)", "{}", "{'k': 'v'}", "{'k': [1, {'z': None}]}", "[True, False]",
          "a,b", "192.0.2.1", "1+2", "[1", "'5'", '"quoted text"', "'a # b'", "2 words"]
serial = 0


def value(field):
    global serial
    serial = serial % 200 + 1
    return {"address": f"192.0.2.{serial}", "port": 2200 + serial, "key": f"/keys/{serial}"}.get(field, f"{field}{serial}")


def settings(chance, share):
    if R.random() >= share:
        return {}
    return {R.choice(names): value(field) for field, names in NAMES.items() if R.random() < chance}


def quoted(text):
    """A value on an INI host line, where the outer quotes go first."""
    if not any(c in text for c in " '\"#"):
        return text
    return "'" + text + "'" if "'" not in text else '"' + text.replace('"', '\\"') + '"'


def shuffled(group):
    """The order of the keys matters: a setting written below wins."""
    return dict(R.sample(list(group.items()), len(group)))


def host_name():
    return R.choice(["app", "app", "other", "db.example.com", "n[1:2]", "n[2:3]:2222", "app:2201", "app:2202"])


def inventory(name):
    """One file: groups with hosts, their settings and variables."""
    groups = {}
    for group in R.sample(["web", "db", "edge"], R.randint(1, 2)):
        hosts = {host_name(): settings(.35, .7) for _ in range(R.randint(1, 2))}
        groups[group] = (hosts, settings(.2, .25))
    common = settings(.2, .15)
    loose = {host_name(): settings(.35, .7) for _ in range(R.choice([0, 0, 0, 1, 2]))}  # in no group
    # "site" is a group of groups that may have hosts of its own
    inner = R.sample(list(groups), R.randint(1, len(groups))) if R.random() < .3 else []
    site = ({host_name(): settings(.35, .7) for _ in range(R.randint(0, 2))}, settings(.2, .5)) if inner else ({}, {})
    if R.random() < .5:
        # names with a port are read as they are in YAML, only a range has one
        def plain(hosts):
            return {h if "[" in h else h.split(":")[0]: v for h, v in hosts.items()}
        tree = {g: {"hosts": plain(hosts), "vars": own} for g, (hosts, own) in groups.items()}
        if inner:
            tree["site"] = shuffled({"hosts": plain(site[0]), "vars": site[1], "children": {g: tree.pop(g) for g in inner}})
        top = shuffled({"vars": common, "children": tree, "hosts": plain(loose)})
        form = R.choice(["all", "all", "beside", "groups"])
        if form == "groups" and not common and not loose:
            for g in ("web", "db", "edge"):  # a group without hosts yet
                if g not in groups and R.random() < .3:
                    tree[g] = R.choice([None, {}])
            return name + ".yml", json.dumps(tree)
        if form == "beside":  # some groups are next to all
            beside = {g: tree.pop(g) for g in list(tree) if R.random() < .5}
            children = (beside.get("site") or tree.get("site") or {}).get("children", {})
            for g in list(children):  # a child named under site, but written at the top
                if R.random() < .5:
                    beside[g], children[g] = children[g], None
            return name + ".yml", json.dumps(shuffled({"all": top, **beside}))
        return name + ".yml", json.dumps({"all": top})
    text = ""
    if inner:
        groups["site"] = site
    sections = list(groups.items())
    if loose:
        place = R.choice(["", "all", "ungrouped"])  # "" is before the first section
        sections.insert(0 if not place else R.randint(0, len(sections)), (place, (loose, {})))
    for group, (hosts, own) in sections:
        if group:
            text += f"[{group}]" + R.choice(["", "", " # note"]) + "\n"
        for host, words in hosts.items():
            line = host + "".join(f" {k}={v}" for k, v in words.items())
            if R.random() < .3:
                line += " value=" + quoted(R.choice(VALUES))
            text += line + "\n"
        lines = [f"{k}={v}" for k, v in own.items()]
        if group in groups and R.random() < .5:
            lines.append("value" + R.choice(["=", " = "]) + R.choice(VALUES))
        if lines:
            text += f"[{group}:vars]\n" + "\n".join(lines) + "\n"
    if inner:
        text += "[site:children]\n" + "".join(g + "\n" for g in inner)
    if common:
        text += "[all:vars]\n" + "".join(f"{k}={v}\n" for k, v in common.items())
    return name + ".ini", text


def vars_files(where):
    """group_vars and host_vars in a directory, in all the forms they may have."""
    files = {}
    for kind, names in (("group_vars", ["all", "ungrouped", "site", "web", "db"]), ("host_vars", ["app", "other", "n2", "db.example.com"])):
        for name in R.sample(names, 2):
            if R.random() < .7:
                continue
            for path in R.choice([[""], [".yml"], [".yaml"], [".json"], [".yml", ".yaml"], [".yml", "/one.yml"],
                                  ["/one.yml"], ["/two.yml", "/one.yml"], ["/sub/a.yml", "/b.yml"],
                                  [".yml", ".yml~"], ["/one.yml", "/.hidden.yml"], ["/one.yml", "/note.txt"]]):
                files[f"{where}{kind}/{name}{path}"] = json.dumps(settings(.4, 1))
    return list(files.items())


def option(field, variables):
    kind, plugin, name = OPTIONS[field]
    got, _ = C.config.get_config_value_and_origin(name, plugin_type=kind, plugin_name=plugin, variables=variables)
    return "" if got is None else str(got)


def main():
    Display().warning = lambda *args, **kwargs: None  # groups that a case does not have
    init_plugin_loader()
    connection_loader.get("ssh", PlayContext(), "/dev/null")
    become_loader.get("sudo")
    cases = []
    with tempfile.TemporaryDirectory() as root:
        for number in range(COUNT):
            files = [inventory(chr(97 + i)) for i in range(R.randint(1, 3))]
            folders = R.choice([[""], ["", "stage/"]])
            files = [(R.choice(folders) + name, text) for name, text in files]
            sources = [name for name, _ in files]
            if R.random() < .5:
                for folder in sorted({os.path.dirname(name) for name in sources}):
                    files += vars_files(folder and folder + "/")
            files += vars_files("play/")  # next to the playbook
            paths = [os.path.join(root, str(number), name) for name in sources]
            for name, text in files:
                path = os.path.join(root, str(number), name)
                os.makedirs(os.path.dirname(path), exist_ok=True)
                with open(path, "w", encoding="utf-8") as out:
                    out.write(text)
            loader = DataLoader()
            loader.set_basedir(os.path.join(root, str(number), "play"))
            manager = InventoryManager(loader=loader, sources=paths)
            reader = VariableManager(loader=loader, inventory=manager)
            want = {}
            members = {g: sorted(h.name for h in manager.get_hosts(g)) for g in ("all", "ungrouped", "site", "web", "db", "edge")}
            for host in manager.get_hosts():
                variables = reader.get_vars(host=host)
                want[host.name] = {field: option(field, variables) for field in OPTIONS}
                want[host.name]["tier"] = variables.get("tier", "")
                want[host.name]["value"] = variables.get("value", "unset")
            choices = [*members, "*", "w*", "*e*", "n?", "n[12]", "[!a]*", "*.example.com",
                       "app", "n2", "db.example.com", "missing", "~n[12]", "~(app|web)", "~.*b"]
            patterns = {}
            while len(patterns) < 6:
                parts = [R.choice(["", "&", "!"]) + R.choice(choices) for _ in range(R.randint(1, 3))]
                pattern = R.choice([":", ","]).join(parts)
                patterns[pattern] = sorted(h.name for h in manager.get_hosts(pattern))
            cases.append({"files": files, "sources": sources, "want": want, "hosts": members, "patterns": patterns})
    json.dump(cases, sys.stdout)


main()
