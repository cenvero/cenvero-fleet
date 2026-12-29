// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Makes a group, or changes its name and who belongs to it.</summary>
internal sealed partial class GroupDialog : FormDialog
{
    private const int Few = 12;
    private readonly string? was;
    private readonly GroupTag? tag;
    private readonly HashSet<string> chosen;
    private readonly TextBox called;
    private readonly TextBlock count = new() { Style = Paint.Style("Label"), Margin = new Thickness(0, 0, 0, 5) };
    private readonly Note problem = new(ink: "InkAmber", above: 6, isQuiet: true);
    private readonly StackPanel ticks = new() { Padding = new Thickness(12, 5, 12, 5) };
    private string words = "";

    /// <summary>The group that is changed, or none and the servers a new one begins with.</summary>
    public GroupDialog(string? was, IEnumerable<string> servers) : base(was is null ? "New group" : $"Group {was}", "Servers that belong together. You see them together, and can update them or run something on all of them at once", was is null ? "Create group" : "Save")
    {
        (this.was, chosen, tag) = (was, [.. servers], was is null ? null : Main.Model.Grouped.FirstOrDefault(g => g.Name == was)?.Tag);
        called = Fields.Text(was ?? "", _ => Changed(), "Name", "Shop");
        called.IsEnabled = tag?.CanBeRenamed != false;
        Form.Children.Add(Pane.Field("Name", new StackPanel { Children = { called, problem } }, tag is { CanBeRenamed: false } ? $"It is named after the tag {tag.Expression}. Playbooks and access that go by this tag follow the group" : "", above: 16));
        var list = new StackPanel { Margin = new Thickness(0, 16, 0, 0), Children = { count } };
        if (Main.Model.Servers.Count > Few)
        {
            var find = Fields.Text("", text => { words = text.Trim(); ShowServers(); }, "Find a server", "Find a server");
            find.Margin = new Thickness(0, 0, 0, 8);
            list.Children.Add(find);
        }
        list.Children.Add(new Border { Style = Paint.Style("FieldBox"), Padding = default, Child = new ScrollViewer { MaxHeight = 290, Content = ticks } });
        Form.Children.Add(list);
        if (was is not null) SecondaryButtonText = "Delete the group";
        ShowServers();
        Changed();
        if (was is null) Opened += (_, _) => called.Focus(FocusState.Programmatic);
    }

    /// <summary>What it is called once it was saved.</summary>
    public string? Made { get; private set; }

    private string Typed => called.Text.Trim();
    /// <summary>Under its old name the group keeps the tag it goes by.</summary>
    private GroupTag Wanted => Typed == was && tag is not null ? tag : new(Typed);

    private string? Wrong => Typed == was ? null : GroupTag.Problem(called.Text, Main.Model.Groups.Where(g => g != was));

    protected override bool Ready => Typed.Length > 0 && chosen.Count > 0 && Wrong is null;

    private void ShowServers()
    {
        ticks.Children.Clear();
        foreach (var server in Main.Model.Servers.Where(s => s.Name.Contains(words, StringComparison.CurrentCultureIgnoreCase)))
            ticks.Children.Add(Inputs.Tick(GroupTag.Of(server.Tags) is not null && server.Group != was ? $"{server.Name}, now in {server.Group}" : server.Name, chosen.Contains(server.Name), on => { if (on) chosen.Add(server.Name); else chosen.Remove(server.Name); Changed(); }));
    }

    private void Changed()
    {
        count.Text = chosen.Count switch { 0 => "Servers", 1 => "1 server", var n => $"{n} servers" };
        problem.Text = Wrong ?? "";
        Check();
    }

    protected override bool WorksAlone => true;
    protected override async Task Do(FleetClient client, bool yes)
    {
        await Main.Model.Retag(Wanted.Changes(Main.Model.Servers, was, chosen));
        Made = Wanted.Name;
    }
}

/// <summary>Labels of one's own on a server, to find it and to choose it for playbooks, commands and access.</summary>
internal sealed partial class TagDialog : FormDialog
{
    private readonly Server server;
    private readonly List<(TextBox Key, TextBox Value, Grid Line)> rows = [];
    private readonly StackPanel lines = new() { Spacing = 7, Margin = new Thickness(0, 16, 0, 0) };
    private readonly Note problem = new(ink: "InkAmber", above: 8, isQuiet: true);

    public TagDialog(Server server) : base($"Tags of {server.Name}", "Labels of your own, such as role=web. Playbooks, commands and access can go by them", "Save")
    {
        this.server = server;
        Form.Children.Add(lines);
        Form.Children.Add(problem);
        Form.Children.Add(new Border { Margin = new Thickness(0, 10, 0, 0), HorizontalAlignment = HorizontalAlignment.Left, Child = Pane.Act("Add a tag", null, () => Add("", "").Focus(FocusState.Programmatic)) });
        foreach (var (key, value) in server.Tags.OrderBy(t => t.Key, StringComparer.Ordinal)) Add(key, value);
        if (rows.Count == 0) Add("", "");
        Changed();
    }

    private List<(string, string)> Typed => [.. rows.Select(r => (r.Key.Text, r.Value.Text))];
    protected override bool Ready => Tagging.Problem(Typed) is null;

    private TextBox Add(string key, string value)
    {
        TextBox name = Fields.Text(key, _ => Changed(), "Name of the tag", "role"), content = Fields.Text(value, _ => Changed(), "Value", "web");
        var gone = new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE711", FontSize = 10 } };
        var equals = new TextBlock { Text = "=", Style = Paint.Style("Quiet"), VerticalAlignment = VerticalAlignment.Center };
        var line = new Grid { ColumnSpacing = 7, ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(150) }, new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        foreach (var (column, item) in new FrameworkElement[] { name, equals, content, gone }.Index()) { Grid.SetColumn(item, column); line.Children.Add(item); }
        var row = (name, content, line);
        rows.Add(row);
        lines.Children.Add(line);
        AutomationProperties.SetName(gone, key.Length > 0 ? $"Remove the tag {key}" : "Remove this tag");
        gone.Click += (_, _) => { rows.Remove(row); lines.Children.Remove(line); Changed(); };
        return name;
    }

    private void Changed() { problem.Text = Tagging.Problem(Typed) ?? ""; Check(); }

    protected override bool WorksAlone => true;
    protected override Task Do(FleetClient client, bool yes) => Main.Model.Retag(Tagging.Change(server.Tags, Typed) is { Count: > 0 } change ? new Dictionary<string, TagSet> { [server.Name] = change } : []);
}

/// <summary>What can be done with a group.</summary>
internal static class GroupMenu
{
    public static MenuFlyout For(MainWindow main, string name)
    {
        var menu = new MenuFlyout();
        List<string> servers = [.. main.Model.In(name).Select(s => s.Name)];
        var jobs = main.Model.Jobs;
        void Add(string text, string glyph, Action action, bool isThere = true)
        {
            if (!isThere) return;
            var item = new MenuFlyoutItem { Text = text, Icon = new FontIcon { Glyph = glyph } };
            item.Click += (_, _) => action();
            menu.Items.Add(item);
        }
        if (name == GroupTag.Without) Add("New group…", "\uE710", () => main.NewGroup());
        else Add("Change the group…", "\uE70F", () => main.EditGroup(name));
        menu.Items.Add(new MenuFlyoutSeparator());
        Add("Run a command…", "\uE943", () => { main.Model.Runner.Aim(servers); main.Go("run"); });
        Add("Look for updates", "\uE721", () => jobs.Ask("check-updates", servers), jobs.Can("check-updates", servers));
        Add("Install updates…", "\uE896", () => jobs.Ask("install-updates", servers), jobs.Can("install-updates", servers));
        Add(servers.Count == 1 ? $"Restart {servers[0]}…" : $"Restart {servers.Count} servers…", "\uE777", () => jobs.Ask("restart", servers), jobs.Can("restart", servers));
        return menu;
    }
}
