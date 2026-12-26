// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>What can be done with servers: the same everywhere.</summary>
internal static class ServerMenu
{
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
            Line();
        }
        Add("Look for updates", "\uE721", () => jobs.Ask("check-updates", names), jobs.Can("check-updates", names));
        Add("Install updates…", "\uE896", () => jobs.Ask("install-updates", names), jobs.Can("install-updates", names));
        Add("Restart a service…", "\uE9F5", () => jobs.Ask("service", names, ("action", "restart")), jobs.Can("service", names));
        Add("Open a port…", "\uE968", () => jobs.Ask("open-port", names), jobs.Can("open-port", names));
        Line();
        Add("Try to reconnect", "\uE703", () => model.Reconnect(one!), one is not null && model.Server(one)?.Health == Health.Offline);
        Add(one is null ? $"Restart {names.Count} servers…" : "Restart…", "\uE777", () => jobs.Ask("restart", names), jobs.Can("restart", names));
        Line();
        Add(names.All(model.Marked.Contains) ? "Remove the mark" : "Mark", "\uE73A", () => model.Mark(names.All(model.Marked.Contains) ? model.Marked.Except(names) : model.Marked.Union(names)), !isOpen);
        // For engineers; everything else has a button.
        Add("Run a command…", "\uE943", () => { model.Runner.Aim(names); main.Go("run"); });
        return menu;
    }

    /// <summary>The names of servers, each a way to its page.</summary>
    public static void Chips(FlowPanel panel, IReadOnlyList<string> names, Action<string>? open, int most = 12)
    {
        panel.Children.Clear();
        foreach (var name in names.Take(most))
        {
            var chip = new Button { Content = name, Style = Paint.Style("ChipButton"), IsHitTestVisible = open is not null, IsTabStop = open is not null };
            if (open is not null) chip.Click += (_, _) => open(name);
            panel.Children.Add(chip);
        }
        if (names.Count <= most) return;
        var more = new TextBlock { Text = $"and {names.Count - most} more", Style = Paint.Style("Quiet"), Margin = new Thickness(4, 7, 0, 0) };
        ToolTipService.SetToolTip(more, string.Join(", ", names));
        panel.Children.Add(more);
    }

    /// <summary>Technical text, small and only when asked for: a link that opens it.</summary>
    public static StackPanel Details(string text)
    {
        var words = new TextBlock { Text = text, Style = Paint.Style("Code"), FontSize = 13, LineHeight = 21, TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true, Margin = new Thickness(20, 16, 20, 18) };
        var box = new Border { Style = Paint.Style("FieldBox"), Padding = new Thickness(0), Visibility = Visibility.Collapsed, Child = new ScrollViewer { MaxHeight = 240, Content = words } };
        var link = new HyperlinkButton { Content = "Details", Style = Paint.Style("LinkButton") };
        link.Click += (_, _) =>
        {
            var opens = box.Visibility == Visibility.Collapsed;
            (box.Visibility, link.Content) = (opens ? Visibility.Visible : Visibility.Collapsed, opens ? "Hide the details" : "Details");
        };
        return new StackPanel { Spacing = 12, Children = { link, box } };
    }
}
