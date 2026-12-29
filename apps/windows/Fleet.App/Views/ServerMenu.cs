// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>What can be done with servers: the same everywhere.</summary>
internal static class ServerMenu
{
    internal const string Configuration = "Configuration", Gear = "\uE713", ConfigurationAbout = "Address, port, group, and how Fleet signs in";

    public static MenuFlyout For(MainWindow main, IReadOnlyList<string> names, bool isOpen = false)
    {
        var menu = new MenuFlyout();
        void Add(string text, string glyph, Action action, bool isThere = true)
        {
            if (!isThere) return;
            var item = new MenuFlyoutItem { Text = text, Icon = new FontIcon { Glyph = glyph } };
            item.Click += (_, _) => action();
            menu.Items.Add(item);
        }
        void Line() { if (menu.Items.Count > 0 && menu.Items[^1] is not MenuFlyoutSeparator) menu.Items.Add(new MenuFlyoutSeparator()); }

        var (model, jobs) = (main.Model, main.Model.Jobs);
        var one = names.Count == 1 ? names[0] : null;
        if (one is not null)
        {
            Add("Open", "\uE8A7", () => main.Open(one), !isOpen);
            Add("Open terminal", "\uE756", () => main.OpenTerminal(one), model.HasTerminal(one));
            Add(TerminalWindow.Called, TerminalWindow.Glyph, () => main.OpenFloating(one), model.CanOpenShell(one));
            if (main.Partner(one) is { } partner) Add($"Side by side with {partner}", "\uF57C", () => main.OpenBoth(one, partner));
            Line();
        }
        if (names is [var first, var second])
        {
            Add("Show both side by side", "\uF57C", () => main.OpenBoth(first, second));
            Add("Open both terminals", "\uE756", () => main.OpenTerminals(first, second), names.All(n => model.HasTerminal(n) && model.Server(n)?.Health != Health.Offline));
            Add("Open both folders", "\uE8B7", () => main.OpenFolders(first, second), names.All(n => model.Server(n)?.Health != Health.Offline));
            Line();
        }
        Add("Look for updates", "\uE721", () => jobs.Ask("check-updates", names), jobs.Can("check-updates", names));
        Add("Install updates…", "\uE896", () => jobs.Ask("install-updates", names), jobs.Can("install-updates", names));
        Add("Restart a service…", "\uE9F5", () => jobs.Ask("service", names, ("action", "restart")), jobs.Can("service", names));
        Add("Open a port…", "\uE968", () => jobs.Ask("open-port", names), jobs.Can("open-port", names));
        Add("Open a tunnel…", "\uE71B", () => main.Go("tunnel:" + one), one is not null && model.HasTunnels(one) && model.Server(one)?.Health != Health.Offline);
        Add("Try something risky…", "\uE72E", () => _ = main.Present(new GuardDialog(one!)), one is not null && model.Has("guards") && model.Server(one) is { IsWindows: false, Health: not Health.Offline });
        Line();
        Add("Reconnect", "\uE703", () => model.Reconnect(one!), one is not null && model.Server(one)?.Health == Health.Offline);
        Add(one is null ? $"Restart {names.Count} servers…" : "Restart…", "\uE777", () => jobs.Ask("restart", names), jobs.Can("restart", names));
        Line();
        var group = new MenuFlyoutSubItem { Text = "Group", Icon = new FontIcon { Glyph = "\uE81E" } };
        List<Server> servers = [.. names.Select(model.Server).OfType<Server>()];
        void Put(string text, bool isNow, Action action)
        {
            var item = new ToggleMenuFlyoutItem { Text = text, IsChecked = isNow };
            item.Click += (_, _) => action();
            group.Items.Add(item);
        }
        foreach (var known in model.Grouped) Put(known.Name, servers.TrueForAll(s => s.Group == known.Name), () => model.Move(names, known.Name));
        if (group.Items.Count > 0) group.Items.Add(new MenuFlyoutSeparator());
        Put("New group…", false, () => main.NewGroup(names));
        if (servers.Exists(s => GroupTag.Of(s.Tags) is not null)) Put("No group", false, () => model.Move(names, null));
        if (model.Has("tags")) menu.Items.Add(group);
        Add($"{Configuration}…", Gear, () => main.Configure(one!), one is not null && model.Has("connection"));
        Add("Tags…", "\uE8EC", () => main.EditTags(one!), one is not null && model.Has("tags"));
        Line();
        Add(names.All(model.Marked.Contains) ? "Remove the mark" : "Mark", "\uE73A", () => model.Mark(names.All(model.Marked.Contains) ? model.Marked.Except(names) : model.Marked.Union(names)), !isOpen);
        // For engineers; everything else has a button.
        Add("Run a command…", "\uE943", () => { model.Runner.Aim(names); main.Go("run"); });
        return menu;
    }

    /// <summary>Technical text, small and only when asked for: a link that opens it.</summary>
    public static StackPanel Details(string text)
    {
        var words = new TextBlock { Text = text, Style = Paint.Style("Code"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true, Margin = new Thickness(12, 9, 12, 10) };
        var box = new Border { Style = Paint.Style("FieldBox"), Padding = new Thickness(0), Visibility = Visibility.Collapsed, Child = new ScrollViewer { MaxHeight = 240, Content = words } };
        var link = new HyperlinkButton { Content = "Details", Style = Paint.Style("LinkButton") };
        link.Click += (_, _) =>
        {
            var opens = box.Visibility == Visibility.Collapsed;
            (box.Visibility, link.Content) = (opens ? Visibility.Visible : Visibility.Collapsed, opens ? "Hide the details" : "Details");
        };
        return new StackPanel { Spacing = 6, Children = { link, box } };
    }
}
