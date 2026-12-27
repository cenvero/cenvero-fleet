// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>How a kind of server is set up: its services, and what its firewall lets in.</summary>
public sealed partial class TemplatesView : FeaturePart
{
    /// <summary>Which server is looked at stays while the list is read again.</summary>
    private TemplateAbout? about;

    public TemplatesView() : base("Templates", new(
        new("name", "Name", 130, 0.5, sorts: false), new("description", "Description", 160, 1, leaves: 1, sorts: false), new("services", "Services", 70, right: true, leaves: 2, sorts: false), new("ports", "Ports", 110, right: true, sorts: false)), "templates") =>
        Sheet.Empty = Bars.Beginning("No templates", "A template says which services and ports a kind of server has, such as a web server. Then a new one is set up like the others", Pane.Act("New template", null, Make));

    public override string? New => "New template";
    protected override string? First => Features.Templates.FirstOrDefault()?.Name;
    public override void Make() => Fill(new TemplateForm(null, Close));
    internal void Edit(string name) => Fill(new TemplateForm(name, _ => { about = null; Close(name); }));

    protected override void Show() => Sheet.Show([.. Features.Templates.Select(item =>
    {
        var ports = string.Join(", ", item.Ports ?? []);
        return new SheetRow(item.Name, $"{item.Description} {item.Services} {ports} {item.Error}", $"{item.Name}, {item.Description}, {item.Services} services{(ports.Length > 0 ? $", ports {ports}" : "")}", () =>
            [Cell.Text(item.Name, "InkText", strong: true), string.IsNullOrEmpty(item.Error) ? Cell.Text(item.Description ?? "") : Cell.Text(item.Error, "InkRed"), Cell.Text(item.Services is { } count ? $"{count}" : "–", "InkText", right: true), Cell.Text(ports.Length > 0 ? ports : "–", "InkText", right: true, code: ports.Length > 0)]);
    })]);

    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked)
    {
        if (Features.Templates.FirstOrDefault(t => t.Name == picked) is not { } item) { about = null; return ("", "none", () => []); }
        if (about?.Kept != item.Name) about = new(item.Name, () => Edit(item.Name));
        var shown = about;
        shown.Look(item);
        return (item.Name, item.Name, () => [shown]);
    }

    /// <summary>For the pictures.</summary>
    internal void Pretend(string server) => about?.Choose(server);
}

/// <summary>What a template has, and what it would change on a server.</summary>
internal sealed partial class TemplateAbout : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly StackPanel head = new() { Margin = new Thickness(0, 0, 0, 16) }, steps = new() { Spacing = 6 };
    private readonly ContentControl parts = Holder(), used = Holder();
    private readonly Note problem = new(ink: "InkRed", above: 8);
    private readonly Sending status = new();
    private readonly ComboBox list;
    private readonly Border setup;
    private readonly Action edit;
    private Feature.Template item = new("");
    private Feature.TemplateText? text;
    private Feature.TemplatePlan? plan;
    private string server = "", shown = "";
    private int asking;

    public TemplateAbout(string name, Action edit)
    {
        (Kept, this.edit) = (name, edit);
        list = Inputs.Server("", chosen => { server = chosen; Plan(); });
        setup = Pane.Part("Set up a server like this", list, problem, steps, status);
        Content = new StackPanel { Children = { head, parts, setup, used } };
    }

    private static ContentControl Holder() => new() { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch };
    public string Kept { get; }

    public void Look(Feature.Template now)
    {
        var print = $"{now.Description} {now.Services} {string.Join(',', now.Ports ?? [])} {string.Join(',', now.UsedBy ?? [])} {now.Error}";
        if (print == shown) return;
        (item, shown) = (now, print);
        Redraw();
        Read();
    }

    public void Redraw()
    {
        head.Children.Clear();
        head.Children.Add(Pane.Title(Kept));
        if (!string.IsNullOrEmpty(item.Description)) head.Children.Add(Pane.Words(item.Description));
        if (!string.IsNullOrEmpty(item.Error)) head.Children.Add(Pane.Words(item.Error, "InkRed"));
        head.Children.Add(Pane.Acts(Pane.Act("Change", null, edit), Pane.Act("Delete…", null, Delete, "BareButton")));
        used.Content = item.UsedBy is not { Count: > 0 } servers ? null : Pane.Part("Used by", servers.Select(name => Pane.Line(name, "", main.Model.Server(name)?.Group ?? "", go: () => main.Open(name))));
        setup.BorderBrush = Paint.Brush("Line");
        // The last part has no line below it.
        if (used.Content is Border last) last.BorderThickness = default;
        setup.BorderThickness = new Thickness(0, 0, 0, used.Content is null ? 0 : 1);
        ShowText();
        ShowPlan();
    }

    private async void Read()
    {
        try { text = main.Model.IsDemo ? DemoFeatures.Template : main.Model.Client is { } client ? await client.Template(Kept) : null; }
        // The list says what is wrong with it.
        catch (FleetError) { text = null; }
        ShowText();
    }

    private void ShowText() => parts.Content = text is null ? null : Pane.Part("What it sets up",
    [
        .. (text.Services ?? []).Select(s => Pane.Line(s.Name, s.Critical ? "important" : "", "service")),
        .. (text.Ports ?? []).Select(p => Pane.Line($"{p}", Known.Port(p) is var name && name == $"Port {p}" ? "" : name, "port")),
        .. (text.Rules ?? []).Select(r => Pane.Line(r, "", "rule", code: true)),
        text.Firewall is { } wall ? Pane.Line("Firewall", "", wall ? "on" : "off") : null,
    ]);

    internal void Choose(string name) => list.SelectedItem = list.Items.OfType<ComboBoxItem>().FirstOrDefault(i => (string)i.Tag == name);

    /// <summary>Asks the server what it has already. That changes nothing there.</summary>
    private async void Plan()
    {
        var mine = ++asking;
        (plan, problem.Text) = (null, "");
        status.Forget();
        ShowPlan();
        if (server.Length == 0) return;
        problem.Ink = "InkText2";
        problem.Text = "Asking the server";
        try
        {
            var found = main.Model.IsDemo ? DemoFeatures.Plan : main.Model.Client is { } client ? await client.PlanTemplate(Kept, server) : throw new FleetError(0, "offline", "Connect to Fleet to do this");
            if (mine != asking) return;
            (plan, problem.Text) = (found, "");
        }
        catch (FleetError wrong)
        {
            if (mine != asking) return;
            problem.Ink = "InkRed";
            problem.Text = wrong.Message;
        }
        ShowPlan();
    }

    private void ShowPlan()
    {
        steps.Children.Clear();
        steps.Margin = new Thickness(0, plan is null ? 0 : 12, 0, 0);
        if (plan is not { } now) return;
        foreach (var step in now.Steps ?? [])
        {
            var words = new TextBlock { Text = step.Title, Style = Paint.Style("Plain"), TextWrapping = TextWrapping.Wrap, Foreground = Paint.Brush(step.IsThere ? "InkText3" : "InkText") };
            AutomationProperties.SetName(words, step.IsThere ? $"{step.Title}: is so already" : step.Title);
            Grid.SetColumn(words, 1);
            steps.Children.Add(new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new StatusSign { State = step.IsThere ? JobState.Done : JobState.Pending, VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 4, 0, 0) }, words } });
        }
        steps.Children.Add(Pane.Words(now.Changes == 0 ? "It is like this already" : now.Changes == 1 ? "One thing changes" : $"{now.Changes} things change"));
        var apply = Pane.Act("Set it up", null, Apply, main.PrimaryStyle);
        apply.Margin = new Thickness(0, 6, 0, 0);
        AutomationProperties.SetName(apply, $"Set up {server} as {Kept}");
        steps.Children.Add(apply);
    }

    private async void Apply()
    {
        var place = server;
        if (!await status.Send(this, async (client, yes) => { await client.ApplyTemplate(Kept, place, yes); await main.Model.Features.Refresh(["templates"]); }, Wording.Where([place], main.Model.Servers))) return;
        main.Model.Notice = new($"{place} is set up as {Kept}");
        Plan();
    }

    private async void Delete()
    {
        if (!await main.Confirm($"Delete {Kept}?", "Servers that were set up with it stay as they are", "Delete")) return;
        await status.Send(this, async (client, _) => { await client.RemoveTemplate(Kept); await main.Model.Features.Refresh(["templates"]); });
    }
}

/// <summary>A template to fill in, new or as it is.</summary>
internal sealed partial class TemplateForm : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string? known;
    private readonly Action<string?> done;
    private readonly TextBox about, services, ports, rules;
    private readonly ContentControl firewall = new() { IsTabStop = false };
    private readonly Note wrong = new("Ports are numbers from 1 to 65535", "InkAmber", above: 5);
    private readonly Sending status = new();
    private readonly Button save;
    private Feature.TemplateText? before;
    private string called = "", wall = "";
    private bool isReady;

    public TemplateForm(string? known, Action<string?> done)
    {
        (this.known, this.done) = (known, done);
        about = Fields.Text("", _ => Check(), "What it is for", "Web servers of the shop");
        services = Fields.Text("", _ => Check(), "Services, with commas", "nginx, php-fpm", isCode: true);
        ports = Fields.Text("", _ => Check(), "Ports the firewall lets in", "80, 443", isCode: true);
        rules = Fields.Text("", _ => Check(), "More rules, one per line", "allow from 10.0.0.0/8 to any port 22", isCode: true, isLong: true);
        save = Pane.Act("Save", null, Save, main.PrimaryStyle);
        save.KeyboardAccelerators.Add(new KeyboardAccelerator { Key = VirtualKey.S, Modifiers = VirtualKeyModifiers.Control });
        var all = new StackPanel { Children = { Pane.Title(known is null ? "New template" : $"Change {known}") } };
        if (known is null) all.Children.Add(Pane.Field("Name", Fields.Text("", text => { called = text.Trim(); Check(); }, "Name", "web-server"), above: 12));
        all.Children.Add(Pane.Field("What it is for", about, above: 14));
        all.Children.Add(Pane.Field("Services, with commas", services, above: 14));
        all.Children.Add(Pane.Field("Ports the firewall lets in", new StackPanel { Children = { ports, wrong } }, above: 14));
        all.Children.Add(Pane.Field("Firewall", firewall, above: 14));
        all.Children.Add(Pane.Field("More rules, one per line", rules, above: 14));
        all.Children.Add(Pane.Acts(save, Pane.Act("Cancel", null, () => done(known), "BareButton")));
        all.Children.Add(status);
        Content = all;
        ShowFirewall();
        isReady = known is null;
        Check();
        if (known is not null) Read(known);
    }

    private void ShowFirewall() => firewall.Content = Fields.List([new() { Id = "", Title = "Leave it as it is" }, new() { Id = "on", Title = "Switch it on" }, new() { Id = "off", Title = "Switch it off" }], wall, id => { wall = id; Check(); }, "Firewall");

    private async void Read(string name)
    {
        try
        {
            before = main.Model.IsDemo ? DemoFeatures.Template : main.Model.Client is { } client ? await client.Template(name) : throw new FleetError(0, "offline", "Connect to Fleet to do this");
            about.Text = before.Description ?? "";
            services.Text = string.Join(", ", (before.Services ?? []).Select(s => s.Name));
            ports.Text = string.Join(", ", before.Ports ?? []);
            rules.Text = string.Join('\r', before.Rules ?? []);
            wall = before.Firewall switch { true => "on", false => "off", _ => "" };
            ShowFirewall();
            isReady = true;
            Check();
        }
        catch (FleetError refused) { status.Say(refused.Message); }
    }

    /// <summary>The ports that were typed; null when one of them is none.</summary>
    private List<int>? Ports
    {
        get
        {
            List<int> all = [];
            foreach (var part in ports.Text.Split([',', ' '], StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries))
                if (int.TryParse(part, NumberStyles.None, CultureInfo.InvariantCulture, out var port) && port is >= 1 and <= 65535) all.Add(port); else return null;
            return all;
        }
    }

    private void Check()
    {
        if (save is null) return; // still being made
        status.Forget();
        wrong.Visibility = Ports is null ? Visibility.Visible : Visibility.Collapsed;
        save.IsEnabled = isReady && Ports is not null && (known is not null || called.Length > 0);
    }

    private async void Save()
    {
        // What cannot be said here, such as where a service writes its log, stays.
        var there = (before?.Services ?? []).DistinctBy(s => s.Name).ToDictionary(s => s.Name);
        var template = new Feature.TemplateText(known ?? called)
        {
            Description = about.Text.Trim() is { Length: > 0 } words ? words : null,
            Services = [.. services.Text.Split(',', StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries).Distinct().Select(name => there.GetValueOrDefault(name) ?? new(name))],
            Ports = Ports ?? [],
            Rules = [.. rules.Text.ReplaceLineEndings("\n").Split('\n', StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries)],
            Firewall = wall.Length > 0 ? wall == "on" : null,
        };
        if (!await status.Send(this, async (client, _) => { await client.SaveTemplate(template, before); await main.Model.Features.Refresh(["templates"]); })) return;
        main.Model.Notice = new("The template is saved");
        done(template.Name);
    }
}
