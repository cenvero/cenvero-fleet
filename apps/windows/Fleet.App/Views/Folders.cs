// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.Windows.Storage.Pickers;

namespace Fleet.App.Views;

/// <summary>A folder of this PC or of a server; this PC has no name.</summary>
internal sealed record FolderSpot(string Server, string Path)
{
    public string Title => Server.Length > 0 ? Server : "This PC";
    /// <summary>Inside a sentence.</summary>
    public string Spoken => Server.Length > 0 ? Server : "this PC";

    /// <summary>The full path of something in it.</summary>
    public string Child(string relative)
    {
        var separator = Path.Contains('\\') ? '\\' : '/';
        return Path + (Path.EndsWith(separator) ? "" : separator) + relative.Replace('/', separator);
    }

    /// <summary>The side of a pair of folders that is copied, and the other one.</summary>
    public static (FolderSpot From, FolderSpot To) Of(Feature.Sync sync)
    {
        FolderSpot here = new("", sync.Local), there = new(sync.Server, sync.Remote);
        return sync.From == "remote" ? (there, here) : (here, there);
    }
}

/// <summary>Folders that Fleet keeps the same, and how each pair is doing.</summary>
public sealed partial class SyncsView : FeaturePart
{
    public SyncsView() : base("Folders kept the same", new(
        new("name", "Name", 130, 0.5, sorts: false), new("from", "From", 150, 1, leaves: 2, sorts: false), new("to", "To", 150, 1, leaves: 1, sorts: false), new("state", "State", 160, 0.5, sorts: false), new("files", "Files", 60, right: true, leaves: 3, sorts: false)), "syncs") =>
        Sheet.Empty = Bars.Beginning("No folders yet", "Fleet can keep a folder on this PC and one on a server the same. Whatever changes on one side is copied to the other at once", Pane.Act("Keep a folder the same", null, Make));

    public override string? New => "Keep a folder the same";
    protected override string? First => Features.Syncs.FirstOrDefault()?.Id;
    public override void Make() => _ = Main.Present(new SyncDialog());

    private static string Called(Feature.Sync item) => string.IsNullOrEmpty(item.Name) ? item.Local.TrimEnd('\\', '/') is var path ? path[(path.LastIndexOfAny(['\\', '/']) + 1)..] : item.Local : item.Name;
    private static string State(Feature.Sync item) => item.State switch
    {
        "watching" => "The same", "copying" => item.Progress is { } share ? $"Copying, {share.Percent()}" : "Copying", "held" => "Waits for your yes", "paused" => "Paused", "failed" => "Did not work, tries again", var other => Fields.Capital(other),
    };
    private static StatusSign Sign(Feature.Sync item) => item.State switch { "watching" => new() { Health = Health.Ok }, "copying" => new() { State = JobState.Running }, "held" => new() { Health = Health.Attention }, "failed" => new() { Health = Health.Offline }, _ => new() { Health = Health.Pending } };

    protected override void Show() => Sheet.Show([.. Features.Syncs.Select(item =>
    {
        var (from, to) = FolderSpot.Of(item);
        var state = State(item);
        return new SheetRow(item.Id, $"{Called(item)} {state} {item.Files}", $"{Called(item)}: {from.Path} on {from.Spoken} to {to.Path} on {to.Spoken}. {state}", () =>
        [
            Cell.Named(Sign(item), Called(item)), Place(from), Place(to), Cell.Text(state, item.State switch { "failed" => "InkRed", "held" => "InkAmber", _ => "InkText2" }), Cell.Text(item.Files is { } count ? $"{count}" : "–", right: true),
        ]);
    })]);

    private static TextBlock Place(FolderSpot spot)
    {
        var words = Cell.Text(spot.Path, code: true);
        ToolTipService.SetToolTip(words, $"{spot.Title}: {spot.Path}");
        return words;
    }

    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked)
    {
        if (Features.Syncs.FirstOrDefault(s => s.Id == picked) is not { } item) return ("", "none", () => []);
        var (from, to) = FolderSpot.Of(item);
        return (item.Id, $"{item}", () =>
        [
            new StackPanel
            {
                Margin = new Thickness(0, 0, 0, 18),
                Children =
                {
                    Pane.Title(Called(item)), Pane.Words(string.IsNullOrEmpty(item.Error) ? State(item) : item.Error, item.State == "failed" ? "InkRed" : "InkText2"),
                    Pane.Acts(item.State == "paused" ? Pane.Act("Go on", null, () => Change(item, "resume")) : Pane.Act("Pause", null, () => Change(item, "pause")), Pane.Act("Stop", null, () => Stop(item))),
                },
            },
            item.State != "held" ? null : Pane.Part("Waits for you", Pane.Words($"{item.Held ?? 0} files and folders would be deleted on {to.Spoken}. {(string.IsNullOrEmpty(item.HeldWhy) ? "That is a lot at once" : item.HeldWhy)}"), Pane.Acts(Pane.Act("Delete them there, too", null, () => Change(item, "allow"), "GraveButton"))),
            Pane.Part("The way", Pane.Pairs([("From", from.Title, false), ("Folder", from.Path, true), ("To", to.Title, false), ("Its folder", to.Path, true)])),
            Pane.Part("How", Pane.Pairs(
            [
                ("Deletes", item.NoDelete ? "Never" : $"What is gone on {from.Spoken}", false), ("Restart", item.Keep ? "Goes on after it" : "Ends with it", false), ("Last change", item.Last is { } at ? Wording.Ago(at, Model.Now) : "", false),
                ("Left alone", item.Skipped is > 0 and var some ? $"{some} links and the like" : "", false),
            ])),
        ]);
    }

    private void Change(Feature.Sync item, string action) => Model.Attempt(async () => { if (Model.Client is not { } client) return; await client.ChangeSync(item.Id, action); await Features.Refresh(["syncs"]); });
    private async void Stop(Feature.Sync item) { if (await Main.Confirm("Stop keeping them the same?", "All files stay where they are.", "Stop")) Change(item, "stop"); }
}

/// <summary>Begins to keep two folders the same, after showing what that does.</summary>
internal sealed partial class SyncDialog : FormDialog
{
    private readonly TextBox local, remote;
    private readonly ContentControl leads = new() { IsTabStop = false }, choices = new() { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch };
    private readonly StackPanel outlook = new() { Spacing = 4, Margin = new Thickness(0, 14, 0, 0) };
    private string server, asked = "";
    private bool isFromHere, deletes, keeps = true;
    private int asking;

    public SyncDialog(string local = "", string server = "", string remote = "", bool isFromHere = true) : base("Keep a folder the same", "One side leads. Whatever changes there is copied to the other side at once, as long as Fleet runs", "Begin", 540)
    {
        (this.server, this.isFromHere) = (server, isFromHere);
        this.local = Fields.Text(local, _ => Changed(), "Folder on this PC", @"C:\Users\you\site", isCode: true);
        this.remote = Fields.Text(remote, _ => Changed(), "Folder there", "/srv/site", isCode: true);
        var pick = Pane.Act("Choose", null, Pick);
        Grid.SetColumn(pick, 1);
        Form.Children.Add(Pane.Field("Folder on this PC", new Grid { ColumnSpacing = 8, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { this.local, pick } }, above: 16));
        var there = Pane.Field("Folder there", this.remote);
        Grid.SetColumn(there, 1);
        Form.Children.Add(new Grid { Margin = new Thickness(0, 14, 0, 0), ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { Pane.Field("Server", Inputs.Server(server, chosen => { this.server = chosen; ShowSides(); Changed(); })), there } });
        Form.Children.Add(Pane.Field("Who leads", leads, above: 14));
        choices.Margin = new Thickness(0, 10, 0, 0);
        Form.Children.Add(choices);
        Form.Children.Add(outlook);
        ShowSides();
        Changed();
        // What was asked for a form that is gone is of no use.
        Closed += (_, _) => asking++;
    }

    private void ShowSides()
    {
        var there = server.Length > 0 ? server : "the server";
        leads.Content = Fields.Switch([new() { Id = "here", Title = "This PC" }, new() { Id = "there", Title = Fields.Capital(there) == "The server" ? "The server" : there }], isFromHere ? "here" : "there", id => { isFromHere = id == "here"; ShowSides(); Changed(); }, "Who leads");
        choices.Content = new StackPanel
        {
            Children =
            {
                Inputs.Tick(isFromHere ? $"Also delete on {there} what is not on this PC" : $"Also delete on this PC what is not on {there}", deletes, on => { deletes = on; Changed(); }),
                Inputs.Tick("Go on after a restart", keeps, on => { keeps = on; Changed(); }),
            },
        };
    }

    private Feature.NewSync Order => new(server, local.Text.Trim(), remote.Text.Trim(), isFromHere ? "local" : "remote", "", !deletes, keeps);
    protected override bool Ready => server.Length > 0 && local.Text.Trim().Length > 0 && remote.Text.Trim().Length > 0;
    private void Changed() { Check(); Look(); }

    private async void Pick()
    {
        if (await new FolderPicker(Main.AppWindow.Id) { CommitButtonText = "Choose" }.PickSingleFolderAsync() is { Path: var folder }) local.Text = folder;
    }

    /// <summary>What would happen at first, asked once nobody is typing any more.</summary>
    private async void Look()
    {
        var order = Order;
        if ($"{order}" == asked) return;
        asked = $"{order}";
        var mine = ++asking;
        outlook.Children.Clear();
        if (!Ready || Main.Model.Client is not { } client) return;
        outlook.Children.Add(Inputs.About("Looking what would be copied"));
        await Task.Delay(600);
        if (mine != asking) return;
        try
        {
            var plan = await client.PlanSync(order);
            if (mine != asking) return;
            outlook.Children.Clear();
            var words = plan.Copy == 0 && plan.Delete == 0 ? "Both are the same already" : $"At first {plan.Copy} {(plan.Copy == 1 ? "file is" : "files are")} copied{(plan.Bytes is { } bytes ? $", {Numbers.Bytes(bytes)}" : "")}{(plan.Delete > 0 ? $", and {plan.Delete} deleted" : "")}";
            outlook.Children.Add(new Note(words, plan.Delete > 0 ? "InkAmber" : "InkText"));
            var goes = (plan.Files ?? []).Where(f => f.Action == "delete").ToList();
            foreach (var item in goes.Take(5)) outlook.Children.Add(new TextBlock { Text = $"– {item.Path}", Style = Paint.Style("Code"), TextTrimming = TextTrimming.CharacterEllipsis });
            if (plan.Delete > 5) outlook.Children.Add(new TextBlock { Text = $"and {plan.Delete - 5} more", Style = Paint.Style("Quiet") });
            if (!string.IsNullOrEmpty(plan.Held)) outlook.Children.Add(Inputs.About(plan.Held));
        }
        catch (FleetError problem) { if (mine != asking) return; outlook.Children.Clear(); outlook.Children.Add(new Note(problem.Message, "InkRed")); }
    }

    protected override async Task Do(FleetClient client, bool yes)
    {
        await client.StartSync(Order with { Confirmed = yes });
        await Main.Model.Features.Refresh(["syncs"]);
    }
}

/// <summary>Two folders held against each other, with a way to bring over what is missing.</summary>
internal sealed partial class CompareDialog : ContentDialog
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly FolderSpot a, b;
    private readonly Sheet sheet = new() { Called = "Differences", Columns = new(new("path", "File", 260, 1, sorts: false), new("size", "Size", 150, right: true, leaves: 1, sorts: false), new("act", "", 190, right: true, sorts: false)) };
    private readonly ContentControl parts = new() { IsTabStop = false };
    private readonly Note status = new("Holding them against each other", above: 14);
    private readonly HashSet<string> done = [];
    private Feature.FolderDiff? result;
    private string shown = "different";

    public CompareDialog(FolderSpot a, FolderSpot b)
    {
        (this.a, this.b) = (a, b);
        Style = Paint.Style("DefaultContentDialogStyle");
        Resources["ContentDialogMaxWidth"] = 860.0;
        (Title, CloseButtonText, DefaultButton) = ("Comparing two folders", "Close", ContentDialogButton.Close);
        sheet.Height = 360;
        sheet.Margin = new Thickness(0, 12, 0, 0);
        sheet.Visibility = Visibility.Collapsed;
        parts.Margin = new Thickness(0, 14, 0, 0);
        Content = new StackPanel
        {
            Width = 760,
            Children = { new TextBlock { Text = $"{a.Title}: {a.Path}", Style = Paint.Style("Code"), TextTrimming = TextTrimming.CharacterEllipsis }, new TextBlock { Text = $"{b.Title}: {b.Path}", Style = Paint.Style("Code"), TextTrimming = TextTrimming.CharacterEllipsis }, parts, status, sheet },
        };
        Look();
    }

    private async void Look()
    {
        try
        {
            if (main.Model.IsDemo) result = DemoFeatures.Folders;
            else if (main.Model.Client is { } client) result = await client.CompareFolders(new(a.Server, a.Path), new(b.Server, b.Path));
        }
        catch (FleetError problem) { (status.Text, status.Ink) = (problem.Message, "InkRed"); return; }
        if (result?.Counts is not { } counts) return;
        var apart = counts.Different + counts.OnlyA + counts.OnlyB + counts.Unsure;
        Title = apart == 0 ? "Both folders are the same" : apart == 1 ? "One thing is different" : $"{apart} things are different";
        if (counts.Different + counts.Unsure == 0) shown = counts.OnlyA > 0 ? "a" : counts.OnlyB > 0 ? "b" : "same";
        parts.Content = Fields.Switch(
        [
            new() { Id = "different", Title = $"Different {counts.Different + counts.Unsure}" }, new() { Id = "a", Title = $"Only on {a.Spoken}: {counts.OnlyA}" }, new() { Id = "b", Title = $"Only on {b.Spoken}: {counts.OnlyB}" }, new() { Id = "same", Title = $"The same {counts.Same}" },
        ], shown, id => { shown = id; Show(); }, "What is shown");
        status.Text = result.More ? "Only the first 5000 are listed" : "";
        sheet.Visibility = Visibility.Visible;
        Show();
    }

    private void Show()
    {
        if (result is null) return;
        IReadOnlyList<Feature.FolderEntry> entries = shown switch { "different" => [.. result.Different ?? [], .. result.Unsure ?? []], "a" => result.OnlyA ?? [], "b" => result.OnlyB ?? [], _ => result.Same ?? [] };
        sheet.Empty = Bars.Beginning("Nothing here", shown == "same" ? "No file is the same on both sides" : "Look at the other parts above");
        sheet.Show([.. entries.Select(entry => new SheetRow(entry.Path, $"{shown} {entry} {done.Contains(entry.Path)}", $"{entry.Path}, {Size(entry)}", () => [File(entry), Cell.Text(Size(entry), "InkText3", right: true), Acts(entry)]))]);
    }

    private static Grid File(Feature.FolderEntry entry)
    {
        var words = Cell.Text(entry.Path, "InkText", code: true);
        Grid.SetColumn(words, 1);
        return new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new FontIcon { Glyph = entry.Folder ? "\uE8B7" : "\uE8A5", FontSize = 13, Foreground = Paint.Brush("InkText3") }, words } };
    }

    private static string Size(Feature.FolderEntry entry)
    {
        if (entry is { BytesA: { } one, BytesB: { } other }) return one == other ? Numbers.Bytes(one) : $"{Numbers.Bytes(one)} and {Numbers.Bytes(other)}";
        return string.Join(", ", new[] { entry.Files is { } count ? count == 1 ? "1 file" : $"{count} files" : "", entry.Bytes is { } bytes ? Numbers.Bytes(bytes) : "" }.Where(t => t.Length > 0));
    }

    private FrameworkElement Acts(Feature.FolderEntry entry)
    {
        var acts = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, VerticalAlignment = VerticalAlignment.Center };
        if (done.Contains(entry.Path)) { acts.Children.Add(new StatusSign { State = JobState.Done, Margin = new Thickness(0, 0, 11, 0) }); return acts; }
        void Add(FolderSpot from, FolderSpot to, bool isFolder)
        {
            var act = Pane.Act($"To {to.Spoken}", null, () => Bring(entry, from, to, isFolder), "BareButton");
            AutomationProperties.SetName(act, $"Copy {entry.Path} to {to.Spoken}");
            acts.Children.Add(act);
        }
        if (shown is "different" or "a") Add(a, b, entry.Folder || entry.FolderA);
        if (shown is "different" or "b") Add(b, a, entry.Folder || entry.FolderB);
        return acts;
    }

    private async void Bring(Feature.FolderEntry entry, FolderSpot from, FolderSpot to, bool isFolder)
    {
        if (main.Model.Client is not { } client) return;
        (status.Text, status.Ink) = ($"Copying {entry.Path} to {to.Spoken}", "InkText2");
        try
        {
            await main.Model.Transfer(await client.Copy(from.Server, from.Child(entry.Path), to.Server, to.Child(entry.Path), isFolder));
            done.Add(entry.Path);
            status.Text = "";
            Show();
        }
        catch (FleetError problem) { (status.Text, status.Ink) = (problem.Message, "InkRed"); }
    }
}
