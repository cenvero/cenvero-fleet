// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Diagnostics;
using System.Net;
using System.Net.Sockets;
using System.Text;
using Fleet.App.Views;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Automation.Provider;

namespace Fleet.App;

/// <summary>What one arranges once, for real: settings, limits, whom to tell, backups, scripts, templates, and a server that connects by itself.</summary>
internal static partial class LiveTest
{
    private static async Task UseManaging(MainWindow window, FleetClient client)
    {
        // Only a Linux server can do all of it.
        if (window.Model.Servers.FirstOrDefault(s => s.Os == "linux")?.Name is not { } name) { Console.WriteLine("note no Linux server, so what one arranges is not tried"); return; }
        foreach (var one in new[] { "settings", "alerts", "notify", "backups", "scripts", "templates", "agents", "enroll", "helpers" }) Check($"the daemon offers {one}", window.Model.Has(one));
        await UseSettings(window, client);
        await UseNotices(window);
        await UseBackups(window, client);
        await UseScripts(window, client, name);
        await UseTemplates(window, client, name);
        await UsePrograms(window, client);
        await UseConfiguration(window, client, name);
        await UseFirewalled(window, client);
        window.Go("home");
    }

    /// <summary>The question that is open says yes.</summary>
    private static async Task Agree(MainWindow window, string what, string button)
    {
        await Until(what, () => window.open is { IsLoaded: true } and not NoticeDialog, () => $"{window.open}");
        await Press(window, button);
        await Until("the question is gone", () => window.open is null, () => $"{window.open}", 10);
    }

    private static void Tick(MainWindow window, string name)
    {
        if (Find<CheckBox>(window, name) is { } box) ((IToggleProvider)new CheckBoxAutomationPeer(box).GetPattern(PatternInterface.Toggle)).Toggle(); else Check($"there is a box “{name}”", false);
    }

    /// <summary>What can be set about one server. Afterwards it is as it was.</summary>
    private static async Task UseConfiguration(MainWindow window, FleetClient client, string name)
    {
        Check("the daemon offers connection", window.Model.Has("connection"));
        if (!window.Model.Has("connection")) return;
        var before = await client.ConnectionOf(name);
        Check("one sees how a server is reached", before is { Address.Length: > 0, Identity.Length: > 0, Problem: null }, $"{before}");
        var now = before with { Transfer = new("/tmp", 3) };
        var saved = await client.Save(before.To(now)!);
        Check("only what was changed is saved", saved == now, $"{saved}");
        Check("and it can be changed back", await client.Save(saved.To(before)!) == before, $"{await client.ConnectionOf(name)}");
        Check("where nobody answers it asks first", await Refused(() => client.Save(before.To(before with { Port = 9 })!)) == "confirm-required");
        // The other servers are at the same address, each with an agent of its own.
        foreach (var other in window.Model.Servers.Where(s => s.Name != name).ToList())
        {
            var place = await client.ConnectionOf(other.Name);
            if (place.CallsHome || place.Identity == before.Identity || (place.Address, place.Port) == (before.Address, before.Port)) continue;
            var wrong = before.To(before with { Address = place.Address, Port = place.Port }, confirmed: true)!;
            Check("another server is never taken for it", await Refused(() => client.Save(wrong)) == "another-server");
            break;
        }
        Check("the server is where it was", await client.ConnectionOf(name) == before, $"{await client.ConnectionOf(name)}");
    }

    private static async Task UseSettings(MainWindow window, FleetClient client)
    {
        var features = window.Model.Features;
        Feature.Setting? Of(string key) => features.Settings.FirstOrDefault(s => s.Key == key);
        string All() => string.Join(" | ", features.Settings.Select(s => $"{s.Key}={s.Text}"));
        Check("every setting explains itself", features.Settings.Count > 5 && features.Settings.All(s => s.Title.Length > 0 && s.Help.Length > 0 && s.Section.Length > 0), All());
        window.Go("settings:fleet");
        await Task.Delay(400);
        if (Of("edit-backups") is not { } setting) return;
        await client.SaveSetting(setting, ManageJson.Value(7), yes: false);
        await Until("a setting is saved", () => Of("edit-backups")?.Number == 7, All);
        await Until("the page shows it", () => Find<NumberBox>(window, setting.Title)?.Value == 7, () => $"{Find<NumberBox>(window, setting.Title)?.Value}");
        Check("a setting changed meanwhile is not overwritten", await Refused(() => client.SaveSetting(setting, ManageJson.Value(8), yes: false)) == "conflict");
        if (Find<NumberBox>(window, setting.Title) is { } box) box.Value = 4;
        await Until("a number is saved once nobody goes on counting", () => Of("edit-backups")?.Number == 4, All);

        // This one lets other computers in, so it asks first and counts after the next start.
        const string where = "Where servers that call home reach Fleet";
        Type(window, where, "0.0.0.0:9443");
        await Press(window, $"Save: {where}");
        await Until("a setting with consequences asks first", () => window.open is { IsLoaded: true }, () => $"{window.open} {window.Model.Notice?.Text}");
        Check("and says what a yes means", Texts(window.open ?? window.Content).Any(t => t == "0.0.0.0:9443"), string.Join(" | ", Texts(window.open ?? window.Content)));
        await Look(window, "21-setting-asks");
        await Press(window, "Continue");
        await Until("after the yes it is saved", () => Of("listen-address")?.Text == "0.0.0.0:9443", All);
        await Until("the page says that it counts later", () => Texts(window.Content).Any(t => t.StartsWith("One change counts once Fleet has started again", StringComparison.Ordinal)), () => "no remark");
        await Look(window, "21b-settings");

        window.Go("settings:warnings");
        await Until("the limits are there", () => Find<NumberBox>(window, "Alarm for Memory") is not null, () => string.Join(" | ", Texts(window.Content).TakeLast(20)));
        var limits = await client.ReadLimits();
        if (Find<NumberBox>(window, "Alarm for Memory") is { } alarm) alarm.Value = 97;
        await Press(window, "Save the limits");
        var now = limits;
        for (var i = 0; i < 40 && now == limits; i++) { await Task.Delay(100); now = await client.ReadLimits(); }
        Check("limits are saved", now.Memory.Critical == 97 && now.Cpu == limits.Cpu && now.Disk == limits.Disk, $"{now}");
        await Look(window, "21c-warnings");
        Check("limits changed meanwhile are not overwritten", await Refused(() => client.SaveLimits(limits, limits)) == "conflict");
        await client.SaveLimits(limits, now);
    }

    /// <summary>A small program of this PC gets the messages.</summary>
    private static async Task UseNotices(MainWindow window)
    {
        var features = window.Model.Features;
        List<Feature.NoticeTarget> Targets() => features.Notices?.Targets ?? [];
        string All() => string.Join(" | ", Targets());
        var got = "";
        using var listener = new TcpListener(IPAddress.Loopback, 0);
        listener.Start();
        var port = ((IPEndPoint)listener.LocalEndpoint).Port;
        async Task Listen()
        {
            try
            {
                while (true)
                {
                    using var caller = await listener.AcceptTcpClientAsync();
                    await using var stream = caller.GetStream();
                    var bytes = new byte[32 * 1024];
                    var text = "";
                    while (!(text.IndexOf("\r\n\r\n", StringComparison.Ordinal) is > 0 and var end && text.Length > end + 4)) { var read = await stream.ReadAsync(bytes); if (read == 0) break; text += Encoding.UTF8.GetString(bytes, 0, read); }
                    got += text;
                    await stream.WriteAsync("HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"u8.ToArray());
                }
            }
            catch (Exception over) when (over is SocketException or ObjectDisposedException or IOException) { /* the test is over */ }
        }
        _ = Listen();

        window.Go("settings:notifications");
        await Press(window, "Add a place");
        await Until("a place can be filled in", () => window.open is NoticeDialog && Find<TextBox>(window, "Address") is not null, () => $"{window.open}");
        if (Find<SelectorBarItem>(window, "My own program") is { } program) program.IsSelected = true;
        await Task.Delay(300);
        Type(window, "Address", $"http://127.0.0.1:{port}/hooks/live-secret");
        Tick(window, "It is in my own network, Otherwise Fleet sends nothing to such an address");
        await Task.Delay(200);
        await Look(window, "22-new-place");
        await Press(window, "Save");
        await Until("somebody else is told", () => Targets() is [{ Kind: "webhook", Internal: true, Events.Count: 3 }], All);
        Check("the address is not given back", !All().Contains("live-secret", StringComparison.Ordinal), All());
        if (Targets() is not [var target, ..]) return;
        await Press(window, $"Try {target.Shown}");
        await Until("a message arrives there", () => got.Contains("POST /hooks/live-secret", StringComparison.Ordinal), () => got);
        await Until("and the page says so", () => Texts(window.Content).Contains("It arrived"), () => string.Join(" | ", Texts(window.Content).TakeLast(20)));
        await Look(window, "22b-notifications");
        listener.Stop();
        await Press(window, $"Try {target.Shown}");
        await Until("without anybody there it says that it did not", () => Texts(window.Content).Contains("Did not arrive"), () => string.Join(" | ", Texts(window.Content).TakeLast(20)), 60);
        // A change without the address keeps it, and that it may be in the own network.
        await Press(window, $"Change {target.Shown}");
        await Until("it can be changed", () => window.open is NoticeDialog && Find<CheckBox>(window, "It answers again") is not null, () => $"{window.open}");
        Tick(window, "It answers again");
        await Task.Delay(200);
        await Press(window, "Save");
        await Until("a change keeps the address", () => Targets() is [{ Internal: true, Events.Count: 4 } same] && same.Shown == target.Shown, All);
        await Press(window, $"Change {target.Shown}");
        await Until("it opens again", () => window.open is NoticeDialog { IsLoaded: true }, () => $"{window.open}");
        await Press(window, "Remove");
        await Agree(window, "removing it asks first", "Remove");
        await Until("nobody else is told any more", () => Targets().Count == 0, All);
    }

    private static async Task UseBackups(MainWindow window, FleetClient client)
    {
        var features = window.Model.Features;
        List<Feature.Backup> Files() => features.Backups?.Backups ?? [];
        string All() => $"{string.Join(" | ", Files())} {features.Backups?.Schedule} {window.Model.Notice?.Text}";
        window.Go("settings:backup");
        await Press(window, "Back up now");
        await Until("a backup is made", () => Files().Count == 1, All, 60);
        if (Files() is not [var file, ..]) return;
        var contents = await client.LookIntoBackup(file.File);
        Check("one sees what is in it", contents is { Servers: 3, Keys: true, Problem: null or "" } && contents.Words.StartsWith("Can be restored: 3 servers, keys", StringComparison.Ordinal), contents.Words);
        if (Find<ComboBox>(window, "Make them by themselves") is { } every) every.SelectedIndex = 1; else Check("one can choose how often", false);
        await Until("they are made every day", () => features.Backups?.Schedule is { Every: "day", Next: not null }, All);
        await Look(window, "23-backup");
        if (Find<ComboBox>(window, "Make them by themselves") is { } never) never.SelectedIndex = 0;
        await Until("and not any more", () => string.IsNullOrEmpty(features.Backups?.Schedule?.Every), All);
        foreach (var one in Files()) await client.RemoveBackup(one.File);
        await Until("a backup can be deleted", () => Files().Count == 0 && !File.Exists(file.File), All);
    }

    private static async Task UseScripts(MainWindow window, FleetClient client, string name)
    {
        var (features, runner) = (window.Model.Features, window.Model.Runner);
        string All() => $"{string.Join(" | ", features.Scripts)} {window.Model.Notice?.Text}";
        window.Go("scripts");
        await Press(window, "New script");
        await Until("a script can be typed", () => Find<TextBox>(window, "Script text") is not null, () => "no field");
        Type(window, "Name", "live-hello");
        Type(window, "Script text", "# Says hello\necho \"hello from $((40+2))\"\n");
        await Press(window, "Save");
        await Until("a script is kept", () => features.Scripts is [{ Name: "live-hello", Title: "Says hello", Lines: 2 }], All);
        Check("with the text that was typed", (await client.Script("live-hello")).Text == "# Says hello\necho \"hello from $((40+2))\"\n", $"{(await client.Script("live-hello")).Text}");
        Check("a new script never replaces one", await Refused(() => client.SaveScript("live-hello", "echo no\n", null)) == "exists");
        await Until("its text can be changed", () => Find<TextBox>(window, "Script text") is { IsEnabled: true, Text.Length: > 0 }, () => "no text");
        Type(window, "Script text", "# Says hello\necho \"hello again from $((40+2))\"\n");
        var first = features.Scripts.Select(s => s.Changed).FirstOrDefault();
        await Press(window, "Save");
        await Until("a change is kept", () => features.Scripts is [{ Changed: var now }] && now != first, All);
        await Look(window, "24-scripts");
        runner.Watch(client, await client.RunScript("live-hello", [name], yes: false), "live-hello", [name]);
        window.Go("run");
        await Until("it runs, and its answer is there", () => runner is { Ran: "live-hello", Phase: Phase.Done, Answers: [{ Output: "hello again from 42" }] }, () => $"{runner.Phase} {string.Join(" | ", runner.Answers.Select(a => a.Output))} {window.Model.Notice?.Text}");
        await Look(window, "24b-script-ran");
        window.Go("scripts");
        Check("a script can be picked", Snapshots.Choose(window));
        await Press(window, "Delete…");
        await Agree(window, "deleting it asks first", "Delete");
        await Until("a script can be deleted", () => features.Scripts.Count == 0, All);
    }

    private static async Task UseTemplates(MainWindow window, FleetClient client, string name)
    {
        var features = window.Model.Features;
        string All() => $"{string.Join(" | ", features.Templates.Select(t => $"{t.Name} {t.Services} {string.Join(',', t.Ports ?? [])} {string.Join(',', t.UsedBy ?? [])}"))} {window.Model.Notice?.Text}";
        window.Go("templates");
        await Press(window, "New template");
        await Until("a template can be typed", () => Find<TextBox>(window, "Services, with commas") is not null, () => "no field");
        Type(window, "Name", "live");
        Type(window, "What it is for", "For the test");
        Type(window, "Services, with commas", "cron");
        Type(window, "Ports the firewall lets in", "8443, x");
        await Task.Delay(200);
        Check("a wrong port cannot be saved", Find<Button>(window, "Save") is { IsEnabled: false });
        Type(window, "Ports the firewall lets in", "8443");
        await Press(window, "Save");
        await Until("a template is kept", () => features.Templates.Any(t => t is { Name: "live", Services: 1, Ports: [8443] }), All);
        Check("a template can be picked", Snapshots.Choose(window, "live"));
        (window.Page as TemplatesView)?.Pretend(name);
        await Until("one sees what it would change", () => Find<Button>(window, $"Set up {name} as live") is not null, () => string.Join(" | ", Texts(window.Content).TakeLast(20)), 60);
        var plan = await client.PlanTemplate("live", name);
        Check("step by step", plan is { Changes: > 0, Steps.Count: > 0 } && plan.Steps.TrueForAll(s => s.Title.Length > 0), $"{plan.Changes} {string.Join(" | ", plan.Steps ?? [])}");
        await Look(window, "25-templates");
        var before = await client.Template("live");
        await client.SaveTemplate(before with { Description = "Changed", Ports = [] }, before);
        Check("a template changed meanwhile is not overwritten", await Refused(() => client.SaveTemplate(before with { Description = "Lost" }, before)) == "conflict");
        await Until("a change is kept", () => features.Templates.Any(t => t is { Name: "live", Description: "Changed" }), All);
        // Without a port it only has Fleet look after a service, which any server can.
        (window.Page as TemplatesView)?.Pretend("");
        (window.Page as TemplatesView)?.Pretend(name);
        await Until("only the service is left", () => Texts(window.Content).Contains("One thing changes"), () => string.Join(" | ", Texts(window.Content).TakeLast(20)), 60);
        await Press(window, $"Set up {name} as live");
        await Until("setting it up asks first", () => window.open is { IsLoaded: true }, () => $"{window.open} {window.Model.Notice?.Text}");
        await Look(window, "25b-template-asks");
        await Agree(window, "with all that changes", "Continue");
        await Until("a server is set up with it", () => features.Templates.Any(t => t.UsedBy is [var used] && used == name), All);
        await client.RemoveTemplate("live");
        await Until("a template can be removed", () => features.Templates.All(t => t.Name != "live"), All);
    }

    /// <summary>The agents, and the programs that can learn Fleet.</summary>
    private static async Task UsePrograms(MainWindow window, FleetClient client)
    {
        var features = window.Model.Features;
        Check("every server has its agent on the list", features.Agents?.Agents?.Count == 3, $"{string.Join(" | ", features.Agents?.Agents ?? [])}");
        // A build without a version has nothing to give to the servers, and says so.
        Check("agents are updated only by a release", await Refused(() => client.UpdateAgents([.. window.Model.Servers.Select(s => s.Name)], yes: true)) == "unsupported");
        window.Go("settings:updates");
        await Task.Delay(500);
        foreach (var on in new[] { false, true })
        {
            if (Find<ToggleSwitch>(window, "Update them by themselves") is { } toggle) toggle.IsOn = on; else Check("one can choose whether agents are updated", false);
            await Until(on ? "and so again" : "agents are not updated by themselves any more", () => features.Rounds?.Enabled == on, () => $"{features.Rounds} {window.Model.Notice?.Text}");
        }
        await Look(window, "26-updates");

        string Helpers() => string.Join(" | ", features.Helpers);
        Check("programs that can learn Fleet are known", features.Helpers.Count > 0 && features.Helpers.All(h => h.Name.Length > 0), Helpers());
        window.Go("settings:helpers");
        // Only where it leaves nothing changed.
        if (features.Helpers.FirstOrDefault(h => h.State == "none") is { } helper)
        {
            await client.Teach(helper.Id, on: true, yes: false);
            await Until("one of them learns it", () => features.Helpers.Any(h => h.Id == helper.Id && h.State == "current"), Helpers);
            await Look(window, "26b-helpers");
            await Press(window, $"{helper.Name}: Forget it");
            await Until("and forgets it", () => features.Helpers.Any(h => h.Id == helper.Id && h.State == "none"), Helpers);
        }
    }

    private static async Task<(int Code, string Text)> Execute(string file, string input, params IReadOnlyList<string> arguments)
    {
        var start = new ProcessStartInfo(file, arguments) { RedirectStandardOutput = true, RedirectStandardError = true, RedirectStandardInput = true, StandardInputEncoding = new UTF8Encoding(false), UseShellExecute = false, CreateNoWindow = true };
        using var run = Process.Start(start)!;
        await run.StandardInput.WriteAsync(input);
        run.StandardInput.Close();
        Task<string> said = run.StandardOutput.ReadToEndAsync(), wrong = run.StandardError.ReadToEndAsync();
        await run.WaitForExitAsync();
        return (run.ExitCode, await said + await wrong);
    }

    /// <summary>
    /// A server that Fleet cannot reach: the small Linux system gets the code and connects by itself.
    /// The setting for it was changed before, and counts once Fleet has started again.
    /// </summary>
    private static async Task UseFirewalled(MainWindow window, FleetClient client)
    {
        const string system = "fleet-live", name = "far-away";
        var model = window.Model;
        string All() => $"{string.Join(" | ", model.Features.Enrolling?.Servers ?? [])} listening {model.Features.Enrolling?.Listening} port {model.Features.Enrolling?.Port}, {string.Join(' ', model.Servers.Select(s => $"{s.Name} {s.Health}"))}, {model.Notice?.Text}";
        if (Environment.GetEnvironmentVariable("FLEET_PROGRAM") is not { } program) return;
        var old = model.Client;
        await Execute(program, "", "stop");
        await Until("the app starts Fleet again", () => model.Client is not null && model.Client != old && model.Online, () => $"{model.Online} {model.Setup}", 60);
        await Until("others can reach it now", () => model.Features.Enrolling is { Listening: true, Port: 9443 }, All);

        window.Go("home");
        window.AddServer();
        await Until("the dialog for a new server opens again", () => window.open is AddServerDialog { IsLoaded: true }, () => $"{window.open}");
        if (window.open is not AddServerDialog dialog) return;
        if (Find<SelectorBarItem>(window, "It is behind a firewall") is { } far) far.IsSelected = true; else Check("one can say that it is behind a firewall", false);
        await Until("it asks where the server finds this PC", () => Find<TextBox>(window, "Where it finds this PC") is not null, () => string.Join(" | ", Texts(dialog)));
        Type(window, "Name", name);
        Type(window, "Where it finds this PC", "127.0.0.1");
        await Task.Delay(300);
        dialog.Group.Pretend(GroupChoice.New, "Far group");
        await Look(window, "27-firewall");
        await Press(window, "Make the code");
        var form = dialog.Pretend(withCode: false);
        await Until("a server behind a firewall gets its code", () => form.Given is { Code.Length: > 0 }, () => string.Join(" | ", Texts(dialog)));
        if (form.Given is not { } given) return;
        await Until("it is in its group from then on", () => model.Server(name)?.Group == "Far group", () => $"{model.Server(name)} {dialog.Apart}");
        Check("the code is in nothing else", !given.Paste.Contains(given.Code, StringComparison.Ordinal) && !given.ByHand.Contains(given.Code, StringComparison.Ordinal), given.ByHand);
        await Look(window, "27b-code");
        if (Environment.GetEnvironmentVariable("FLEET_LIVE_LINUX") is not { Length: > 0 })
        {
            Console.WriteLine("skip connecting by itself: there is no Linux server");
            dialog.Hide();
            await client.CancelEnroll(name);
            return;
        }
        // What the line does there, by hand: the code goes into a file that only its owner can read.
        var kept = await Execute("wsl.exe", given.Code, "-d", system, "--", "sh", "-c", "umask 077 && cat > /root/fleet-code");
        Check("the code is on the server", kept.Code == 0, kept.Text);
        var agent = Execute("wsl.exe", "", "-d", system, "--", "/root/fleet-agent", "reverse", "--controller", given.Controller ?? "", "--server-name", name, "--controller-fingerprint", given.Fingerprint ?? "",
            "--enroll-token-file", "/root/fleet-code", "--host-key", "/root/far-host", "--known-hosts", "/root/far-known", "--metrics-queue", "/root/far-queue");
        await Until("it connects by itself, and the dialog says so", () => form.HasArrived, () => $"{All()} {(agent.IsCompleted ? agent.Result.Text : "the agent runs")}", 60);
        await Look(window, "27c-arrived");
        await Press(window, $"Open {name}");
        await Until("its page opens", () => window.Page is ServerPage { Server: name }, () => $"{window.Page}");
        await Until("the focus goes along to it", () => Microsoft.UI.Xaml.Input.FocusManager.GetFocusedElement(window.Content.XamlRoot) is DependencyObject at && AutomationProperties.GetName(at) != "Connected", () => "it is at the lower edge", 5);
        await Until("Fleet can talk to it", () => model.Server(name)?.Health == Health.Ok, All, 60);
        await Look(window, "27d-far-away");
        await Execute("wsl.exe", "", "-d", system, "--", "pkill", "-f", "far-host");
        await model.Client!.Command(["server", "remove"], ["--force", "--", name]);
        await Until("the list is as before again", () => model.Servers.Count == 3 && model.Servers.All(s => s.Name != name), All, 60);
    }
}
