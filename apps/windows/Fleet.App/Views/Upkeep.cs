// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Automation.Peers;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>The checks of a server, what is wrong first.</summary>
public sealed partial class HealthPanel : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string server;
    private readonly CancellationToken left;
    private readonly Sheet sheet = new() { Called = "Checks", RowHeight = 54, Columns = new(new("check", "Check", 260, 1, sorts: false), new("act", "", 150, right: true, sorts: false)) };
    private readonly ContentControl head = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private Feature.HealthRow? thorough;
    private DateTimeOffset? asked = DateTimeOffset.MinValue;
    private bool isBusy;
    private string problem = "", shown = "-";

    public HealthPanel(string server, CancellationToken left)
    {
        (this.server, this.left) = (server, left);
        sheet.Above = head;
        Content = sheet;
        main.Model.Features.PropertyChanged += Changed;
        left.Register(() => main.Model.Features.PropertyChanged -= Changed);
        Show();
        Look(again: false);
    }

    public void Redraw() { shown = "-"; Show(); }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName != "health") return;
        // Again when the list has news about it.
        if (main.Model.Features.HealthOf(server)?.AsOf is { } at && at != asked) Look(again: false); else Show();
    }

    private async void Look(bool again)
    {
        asked = main.Model.Features.HealthOf(server)?.AsOf;
        if (main.Model.IsDemo || main.Model.Client is not { } client) return;
        (isBusy, problem) = (again, "");
        Show();
        try { thorough = await client.Doctor(server, again, left) ?? thorough; }
        catch (OperationCanceledException) { return; }
        // A system that cannot be looked at like this still has the checks of the list.
        catch (FleetError refused) when (refused.Code == "unsupported") { if (again) try { await client.CheckHealth(server); } catch (FleetError) { /* the list says so */ } }
        catch (FleetError refused) { if (again) problem = refused.Message; }
        isBusy = false;
        Show();
    }

    private void Show()
    {
        var row = thorough ?? main.Model.Features.HealthOf(server);
        List<Feature.HealthCheck> checks = [.. (row?.Checks ?? []).OrderBy(c => c.State switch { "problem" => 0, "unknown" => 1, _ => 2 }).ThenBy(c => c.Title, StringComparer.CurrentCulture)];
        var bad = checks.Count(c => c.State == "problem");
        var said = problem.Length > 0 ? problem : row?.Error ?? "";
        var title = checks.Count == 0 ? "Checks" : bad == 0 ? "Everything is fine" : bad == 1 ? "One thing to look at" : $"{bad} things to look at";
        var more = isBusy ? "looking now" : row?.AsOf is { } at ? $"checked {Wording.Ago(at, main.Model.Now)}" : "";
        var now = $"{title} {more} {said}";
        if (now != shown)
        {
            shown = now;
            var act = Pane.Act("Check now", null, () => Look(again: true));
            act.IsEnabled = !isBusy;
            head.Content = new StackPanel { Children = { Bars.Head(title, more, act), new Note(said, "InkRed") { Margin = new Thickness(20, 0, 20, 10) } } };
        }
        sheet.Empty = checks.Count == 0 && said.Length == 0 ? Bars.Beginning(row is null ? "Asking the server" : "Nothing was checked yet", "Whether the disk has room, the clock is right, and so on") : null;
        sheet.Show([.. checks.Select(check =>
        {
            var offer = check.Fix is { } fix && main.Model.Jobs.Can(fix.Task, server) ? main.Model.Jobs.Offer(fix.Task) : null;
            return new SheetRow(check.Id, $"{check} {offer?.Id}", $"{check.Title}. {check.Detail}", () =>
            {
                var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { new TextBlock { Text = check.Title, Style = Paint.Style("Plain") } } };
                if (!string.IsNullOrEmpty(check.Detail)) words.Children.Add(new TextBlock { Text = check.Detail, Style = Paint.Style("Reading"), TextWrapping = TextWrapping.NoWrap, TextTrimming = TextTrimming.CharacterEllipsis });
                Grid.SetColumn(words, 1);
                var act = offer is null ? null : Pane.Act(offer.Title, null, () => main.Model.Jobs.Ask(offer.Id, [server]));
                if (act is not null) (act.HorizontalAlignment, act.VerticalAlignment) = (HorizontalAlignment.Right, VerticalAlignment.Center);
                var sign = check.State switch { "ok" => new StatusSign { State = JobState.Done }, "problem" => new StatusSign { Health = Health.Attention }, _ => new StatusSign { Health = Health.Pending } };
                return [new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { sign, words } }, act ?? (FrameworkElement)new Grid()];
            });
        })]);
    }
}

/// <summary>Files of a server that should stay as they are, and what has changed in them.</summary>
public sealed partial class ChangesPanel : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string server;
    private readonly CancellationToken left;
    private readonly Sheet sheet = new() { Called = "Watched files", Columns = new(new("path", "File", 220, 1, sorts: false), new("state", "State", 250, 0.6, right: true, sorts: false)) };
    private readonly ContentControl head = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly Border below = new() { BorderThickness = new Thickness(0, 1, 0, 0), Visibility = Visibility.Collapsed };
    private readonly Sending status = new(above: 0) { Margin = new Thickness(20, 0, 20, 10) };
    private Feature.FileDiff? diff;
    private string problem = "", shownHead = "-", shownBelow = "-", read = "";

    public ChangesPanel(string server, CancellationToken left)
    {
        (this.server, this.left) = (server, left);
        sheet.Above = head;
        sheet.Picks += () => { Read(); ShowBelow(); };
        Grid.SetRow(below, 1);
        Content = new Grid { RowDefinitions = { new RowDefinition(), new RowDefinition { Height = GridLength.Auto } }, Children = { sheet, below } };
        main.Model.Features.PropertyChanged += Changed;
        left.Register(() => main.Model.Features.PropertyChanged -= Changed);
        Show();
    }

    public void Redraw() { (shownHead, shownBelow) = ("-", "-"); Show(); }
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName == "drift") Show(); }

    private Feature.WatchedServer? Watched => main.Model.Features.WatchedOn(server);
    private List<Feature.WatchedFile> Files => [.. (Watched?.Files ?? []).OrderBy(f => f.IsAsItWas).ThenBy(f => f.Path, StringComparer.Ordinal)];
    private Feature.WatchedFile? Picked => Files.Find(f => f.Path == sheet.Picked);

    private string Words(Feature.WatchedFile file) => file.State switch
    {
        "unchanged" => "As it was", "missing" => file.HasWhy ? file.Why! : "Gone",
        "changed" => file.HasWhy ? "Another user’s link has its place" : file.Changes is [var one] ? Fields.Capital(one) : file.Seen is { } at ? $"Changed {Wording.Ago(at, main.Model.Now)}" : "Changed",
        _ => file.HasWhy ? "Could not be looked at" : "Not looked at yet",
    };

    private void Show()
    {
        var files = Files;
        var more = Watched?.Captured is { } at ? $"kept as they were {Wording.Ago(at, main.Model.Now)}" : "";
        var now = $"{files.Count > 0} {more} {Watched?.Error}";
        if (now != shownHead)
        {
            shownHead = now;
            head.Content = files.Count == 0 ? null : new StackPanel { Children = { Bars.Head("Watched files", more, Pane.Act("Look now", null, Look, "BareButton"), Pane.Act("Choose files", null, Choose)), new Note(Watched?.Error ?? "", "InkRed") { Margin = new Thickness(20, 0, 20, 10) } } };
        }
        sheet.Empty ??= Bars.Beginning("No files are watched here", "Choose files that should stay as they are, such as those of the web server. Fleet tells you when one changes, shows what changed and can put it back", Pane.Act("Choose files", null, Choose, "AccentButton"));
        sheet.Show([.. files.Select(file => new SheetRow(file.Path, $"{Words(file)} {file.Link}", $"{file.Path}, {Words(file)}", () =>
            [Called(file), Cell.Text(Words(file), file.HasChanged ? "InkAmber" : "InkText3", right: true)]))]);
        sheet.Picked ??= files.Find(f => f.HasChanged)?.Path;
        Read();
        ShowBelow();
    }

    /// <summary>The file, and where it leads when it is a link.</summary>
    private static Grid Called(Feature.WatchedFile file)
    {
        var cell = Cell.Named(new StatusSign { Health = file.IsAsItWas ? Health.Ok : file.HasChanged ? Health.Attention : Health.Pending }, file.Path, string.IsNullOrEmpty(file.Link) ? "" : $"→ {file.Link}", code: true);
        if (!string.IsNullOrEmpty(file.Link)) ToolTipService.SetToolTip(cell, "A link. The file it leads to is watched with it");
        return cell;
    }

    private async void Read()
    {
        var file = Picked;
        var now = file?.CanBeDecided == true ? $"{file!.Path} {file.Seen}" : "";
        if (now == read) return;
        (read, diff, problem) = (now, null, "");
        if (now.Length == 0) return;
        if (main.Model.IsDemo) diff = DemoFeatures.Difference with { Path = file!.Path };
        else if (main.Model.Client is { } client)
        {
            try { var answer = await client.FileDifference(server, file!.Path, left); if (now != read) return; diff = answer; }
            catch (OperationCanceledException) { return; }
            catch (FleetError refused) { if (now != read) return; problem = refused.Message; }
        }
        ShowBelow();
    }

    /// <summary>What has changed in the picked file, and what can be done about it.</summary>
    private void ShowBelow()
    {
        var file = Picked;
        var tells = file is not null && (file.CanBeDecided || file.HasWhy || file.ContentOnly);
        below.Visibility = tells ? Visibility.Visible : Visibility.Collapsed;
        if (!tells || file is null) { shownBelow = "-"; return; }
        var now = $"{file} {string.Join('|', file.Changes ?? [])} {diff} {problem}";
        if (now == shownBelow) return;
        shownBelow = now;
        below.BorderBrush = Paint.Brush("Line");
        if (status.Parent is Panel old) old.Children.Remove(status);
        if (!file.CanBeDecided) { below.Child = Explain(file); return; }
        var all = new StackPanel
        {
            Children =
            {
                Bars.Head("What has changed", "", Pane.Act("It is right like this", null, () => Accept(file), "BareButton"), Pane.Act("Put the old one back", null, () => Restore(file))), status,
                new Note(problem.Length > 0 ? problem : diff?.Note ?? (diff?.Diff is null ? file.Why ?? "" : ""), problem.Length > 0 ? "InkRed" : "InkText2") { Margin = new Thickness(20, 0, 20, 14) },
            },
        };
        foreach (var (at, said) in (file.Changes ?? []).Index())
        {
            var words = Pane.Words(Fields.Capital(said), "InkText");
            Grid.SetColumn(words, 1);
            all.Children.Insert(2 + at, new Grid { Margin = new Thickness(20, 0, 20, 8), ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new StatusSign { Health = Health.Attention }, words } });
        }
        if (diff?.Diff is { Length: > 0 } text) all.Children.Add(new ScrollViewer { MaxHeight = 270, HorizontalScrollMode = ScrollMode.Auto, HorizontalScrollBarVisibility = ScrollBarVisibility.Auto, Content = Difference(text, diff.Truncated) });
        below.Child = all;
    }

    /// <summary>A file about which there is something to know and little to do.</summary>
    private StackPanel Explain(Feature.WatchedFile file) => new()
    {
        Children =
        {
            file.IsAsItWas ? Bars.Head("Only its content is watched", "", Pane.Act("Watch all of it", null, () => Accept(file, "Its owner and permissions are watched, too, from now on"))) : Bars.Head("Why"),
            new Border { Margin = new Thickness(20, 0, 20, 16), MaxWidth = 560, HorizontalAlignment = HorizontalAlignment.Left, Child = Pane.Words(file.HasWhy ? file.Why! : "It was captured by an earlier version of Fleet, without its owner and who may read or change it. So a change of these would not be noticed") },
        },
    };

    /// <summary>What was taken away and what was added, line by line. Said by signs, not only by color.</summary>
    private static StackPanel Difference(string text, bool isMore)
    {
        var lines = new StackPanel { Padding = new Thickness(0, 0, 0, 12) };
        foreach (var line in DiffLine.Read(text))
        {
            var words = line.Kind == '@' ? new TextBlock { Text = line.Text, Style = Paint.Style("Label") } : new TextBlock { Text = $"{(line.Kind == '+' ? '+' : line.Kind == '-' ? '–' : ' ')} {line.Text}", Style = Paint.Style("Code"), Foreground = Paint.Brush(line.Kind switch { '+' => "InkText", '-' => "InkText3", _ => "InkText2" }), TextDecorations = line.Kind == '-' ? Windows.UI.Text.TextDecorations.Strikethrough : Windows.UI.Text.TextDecorations.None };
            AutomationProperties.SetName(words, line.Kind switch { '+' => $"Added: {line.Text}", '-' => $"Removed: {line.Text}", _ => line.Text });
            lines.Children.Add(new Border { Padding = new Thickness(20, line.Kind == '@' ? 6 : 1, 20, line.Kind == '@' ? 6 : 1), Background = line.Kind == '+' ? Paint.Brush("RowChosen") : null, Child = words });
        }
        if (isMore) lines.Children.Add(new TextBlock { Text = "There is more", Style = Paint.Style("Quiet"), Margin = new Thickness(20, 8, 20, 0) });
        return lines;
    }

    private void Look() => main.Model.Attempt(async () => { if (main.Model.Client is { } client) await client.CheckFiles(server); await main.Model.Features.Refresh(["drift"]); });
    private void Accept(Feature.WatchedFile file, string done = "Fleet compares with this version from now on") => main.Model.Attempt(async () => { if (main.Model.Client is { } client) await client.AcceptFile(server, file.Path); await main.Model.Features.Refresh(["drift"]); }, done);
    private void Choose() => _ = main.Present(new WatchDialog(server, [.. Files.Select(f => f.Path)]));

    private async void Restore(Feature.WatchedFile file)
    {
        Feature.ChangeAnswer? answer = null;
        if (!await status.Send(this, async (client, yes) => { answer = await client.RestoreFile(server, file.Path, yes); await main.Model.Features.Refresh(["guards", "drift"]); }, $"{Wording.Where([server], main.Model.Servers)}\n{file.Path}")) return;
        if (answer is { Changed: false }) main.Model.Notice = new("It was like that already"); else if (answer?.Note is { Length: > 0 } note) main.Model.Notice = new(note);
    }
}

/// <summary>Chooses the files that are watched on a server.</summary>
internal sealed partial class WatchDialog : FormDialog
{
    private static readonly string[] Usual = ["/etc/ssh/sshd_config", "/etc/fstab", "/etc/hosts", "/etc/crontab", "/etc/sudoers", "/etc/nginx/nginx.conf"];
    private readonly string server;
    private readonly List<string> paths;
    private readonly StackPanel list = new();
    private readonly FlowPanel ideas = new() { Gap = 2, Margin = new Thickness(-8, 6, 0, 6) };
    private readonly TextBox box;
    private readonly Button add;

    public WatchDialog(string server, List<string> known) : base($"Watched files on {server}", "Fleet remembers how they look now. If one of them changes later, you see what and can put it back", "Remember them", 540)
    {
        (this.server, paths) = (server, known);
        box = Fields.Text("", _ => add!.IsEnabled = IsPath, "File", "/etc/nginx/conf.d/shop.conf", isCode: true);
        box.PreviewKeyDown += (_, args) => { if (args.Key != VirtualKey.Enter || !IsPath) return; args.Handled = true; Add(box.Text.Trim()); };
        add = Pane.Act("Add", null, () => Add(box.Text.Trim()));
        add.IsEnabled = false;
        Grid.SetColumn(add, 1);
        Form.Children.Add(new Grid { Margin = new Thickness(0, 16, 0, 0), ColumnSpacing = 8, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { box, add } });
        Form.Children.Add(ideas);
        Form.Children.Add(new ScrollViewer { MaxHeight = 220, Content = list });
        Show();
    }

    private bool IsPath => box.Text.TrimStart() is { Length: > 1 } path && (path[0] == '/' || path.Contains(':'));

    private void Add(string path)
    {
        if (!paths.Contains(path)) paths.Add(path);
        box.Text = "";
        Show();
    }

    private void Show()
    {
        ideas.Children.Clear();
        if (Main.Model.Server(server) is not { IsWindows: true }) foreach (var idea in Usual.Where(u => !paths.Contains(u))) ideas.Children.Add(Pane.Act($"+ {idea}", null, () => Add(idea), "BareButton"));
        list.Children.Clear();
        foreach (var path in paths)
        {
            var remove = Pane.Act("Remove", null, () => { paths.Remove(path); Show(); }, "BareButton");
            AutomationProperties.SetName(remove, $"Remove {path}");
            Grid.SetColumn(remove, 1);
            list.Children.Add(new Grid { MinHeight = 30, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { new TextBlock { Text = path, Style = Paint.Style("Code"), VerticalAlignment = VerticalAlignment.Center, TextTrimming = TextTrimming.CharacterEllipsis }, remove } });
        }
        Check();
        PrimaryButtonText = paths.Count == 0 ? "Watch nothing" : "Remember them";
    }

    protected override bool Ready => true;

    protected override async Task Do(FleetClient client, bool yes)
    {
        await client.WatchFiles(server, paths);
        await Main.Model.Features.Refresh(["drift"]);
    }
}
