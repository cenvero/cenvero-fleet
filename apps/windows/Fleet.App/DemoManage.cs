// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>What is arranged in the made-up fleet.</summary>
internal static partial class DemoFeatures
{
    public static readonly IReadOnlyList<Feature.Script> Scripts = Read($$$"""
        {"scripts":[{"name":"backup-postgres","title":"Back up PostgreSQL","text":"#!/bin/bash\n# Back up PostgreSQL\nset -e\n\n/usr/local/bin/backup-postgres --all\nfind /var/backups/postgres -mtime +30 -delete\n","lines":6,"changed":"{{{At(-200)}}}"},
        {"name":"renew-certificates","title":"Renew certificates","text":"# Renew certificates\ncertbot renew -q\n","lines":2,"changed":"{{{At(-900)}}}"},{"name":"who-is-here","title":"Who is signed in","text":"# Who is signed in\nwho\n","lines":2,"changed":"{{{At(-40)}}}"}]}
        """, ManageJson.Default.ScriptList).Scripts!;

    public static readonly IReadOnlyList<Feature.Template> Templates = Read("""
        {"templates":[{"name":"web","description":"Web server basics","services":2,"ports":[80,443],"used_by":["web-01","web-02","web-03"]},{"name":"database","description":"PostgreSQL with daily backups","services":3,"ports":[5432],"used_by":["db-01"]}]}
        """, ManageJson.Default.TemplateList).Templates!;

    public static readonly Feature.TemplateText Template = Read("""
        {"template":{"name":"web","description":"Web server basics","services":[{"name":"nginx","critical":true},{"name":"php-fpm","critical":false}],"ports":[80,443],"rules":["allow from 10.0.0.0/8 to any port 22"],"firewall":true}}
        """, ManageJson.Default.TemplateAnswer).Template;

    public static readonly Feature.TemplatePlan Plan = Read("""
        {"steps":[{"title":"Open port 80","state":"same"},{"title":"Open port 443","state":"new"},{"title":"Look after the service nginx","state":"new"},{"title":"Look after the service php-fpm","state":"new"},{"title":"Switch the firewall on","state":"same"}],"changes":3}
        """, ManageJson.Default.TemplatePlan);

    public static readonly IReadOnlyList<Feature.Setting> Settings = Read("""
        {"settings":[{"key":"metrics-interval","section":"Servers","title":"Measure servers","help":"How often Fleet asks every server for its load, its memory and its disk. More often shows changes sooner and is more work for all","kind":"choice","value":"1m","default":"1m","choices":[{"value":"30s","title":"Every 30 seconds"},{"value":"1m","title":"Every minute"},{"value":"5m","title":"Every 5 minutes"}],"restart":true},
        {"key":"session-grace","section":"Servers","title":"Keep a terminal after the connection breaks","help":"How long a server keeps your terminal when the connection is lost, so that you can go on where you were","kind":"choice","value":"1h","default":"1h","choices":[{"value":"0","title":"Not at all"},{"value":"1h","title":"An hour"},{"value":"24h","title":"A day"}]},
        {"key":"agent-port","section":"Servers","title":"Port of new agents","help":"The port through which Fleet reaches a server that is added from now on. Servers you have already keep theirs","kind":"number","value":2222,"default":2222,"min":1,"max":65535},
        {"key":"edit-backups","section":"Files","title":"Earlier versions of files you edit","help":"How many earlier versions of each file Fleet keeps on this computer, so that you can go back. 0 keeps none","kind":"number","value":3,"default":3,"min":0,"max":100},
        {"key":"edit-require-hash","section":"Files","title":"Programs must say which version they change","help":"A program that changes a file on a server has to name the version it has read. So it cannot overwrite what somebody else did meanwhile","kind":"switch","value":false,"default":false},
        {"key":"listen-address","section":"This computer","title":"Where servers that call home reach Fleet","help":"An address of this computer and a port. 127.0.0.1:9443 is for this computer alone, 0.0.0.0:9443 lets servers in the network connect","kind":"text","value":"0.0.0.0:9443","default":"127.0.0.1:9443","restart":true},
        {"key":"app.enabled","section":"This computer","title":"Apps may connect","help":"The apps on this computer talk to Fleet in the background. Nobody else can use that","kind":"switch","value":true,"default":true,"warning":"This app cannot connect any more then"}]}
        """, ManageJson.Default.SettingList).Settings!;

    public static readonly Feature.WarnLimits WarnLimits = Read("""{"cpu":{"warning":85,"critical":95},"memory":{"warning":85,"critical":95},"disk":{"warning":85,"critical":95},"repeat_hours":6}""", ManageJson.Default.WarnLimits);

    public static readonly Feature.NoticeList Notices = Read("""
        {"targets":[{"id":"n1","kind":"slack","shown":"hooks.slack.com/…","events":["offline","job-failed"]},{"id":"n2","kind":"webhook","shown":"status.example.com/…","events":["offline","online"]}],
        "events":[{"id":"offline","title":"A server stops answering"},{"id":"online","title":"It answers again"},{"id":"job-failed","title":"A job fails"},{"id":"destructive","title":"Something is deleted or restarted"},{"id":"drift","title":"A configuration file changed"},{"id":"alert","title":"A reading is too high"}]}
        """, ManageJson.Default.NoticeList);

    public static readonly Feature.BackupList Backups = Read($$$"""
        {"backups":[{"file":"C:\\Users\\ada\\.cenvero-fleet-backups\\fleet-backup-20261226-020000.tar.gz","created":"{{{At(-12.68)}}}","bytes":48000000,"scheduled":true},{"file":"C:\\Users\\ada\\.cenvero-fleet-backups\\fleet-backup-20261225-020000.tar.gz","created":"{{{At(-36.68)}}}","bytes":47600000,"scheduled":true}],
        "schedule":{"every":"day","keep":7,"folder":"C:\\Users\\ada\\.cenvero-fleet-backups","next":"{{{Next(2, 0, 0)}}}"},"making":false}
        """, ManageJson.Default.BackupList);

    public static readonly Feature.AgentList Agents = Read("""{"version":"v3.0.0","agents":[{"server":"web-01","state":"current","version":"v3.0.0"},{"server":"backup-02","state":"old","version":"v2.7.0"}]}""", ManageJson.Default.AgentList);
    public static readonly Feature.AgentRounds Rounds = Read($$$"""{"enabled":true,"updates":true,"running":false,"last":{"at":"{{{At(-0.6)}}}","updated":2,"current":9,"failed":0,"left":0,"failed_on":[]}}""", ManageJson.Default.AgentRounds);

    public static readonly Feature.Enrolling Enrolling = Read("""{"servers":[],"listening":true,"port":9443,"addresses":["192.168.1.20","10.0.0.20"]}""", ManageJson.Default.Enrolling);
    public static readonly Feature.Enrollment Enrollment = Read($$$"""
        {"server":"shop-pc","code":"an-example-that-lets-nobody-in-7q2m9x","until":"{{{At(24)}}}","controller":"192.168.1.20:9443","fingerprint":"SHA256:Zk3pT1vQx8mWc2LrB7nYd4HsJ0aEuGfKiPo6RtNq9fQ","by_hand":"sudo fleet-agent reverse",
        "line":"f=$(mktemp) && echo H4sIAAAAAAAC/5VWbW/bNhD+7l9xVYPGbiPLTpoVCOAPaZOuAdqmSLIOQ1sYtHSyuUikRlJxjCD/fUdKsiU7GfYhsUU+98a7e84vX0QzLqIZM4teD+IFxjcQ | base64 -d | gzip -d >\"$f\" && $(command -v sudo) sh \"$f\"; rm -f \"$f\"",
        "script":"#!/bin/sh\n# Puts the agent of Fleet on this server.\nset -eu\nprintf 'Code: '\nread -r code\n"}
        """, ManageJson.Default.Enrollment);

    public static readonly IReadOnlyList<Feature.Helper> Helpers = Read("""
        {"agents":[{"id":"claude","name":"Claude Code","found":true,"state":"current","files":[]},{"id":"codex","name":"Codex","found":true,"state":"none","files":[]},{"id":"agents","name":"Programs that read AGENTS.md","found":false,"state":"none","files":[]}]}
        """, ManageJson.Default.HelperList).Agents!;
}
