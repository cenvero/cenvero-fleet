// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Diagnostics;
using System.Globalization;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Documents;
using Microsoft.Windows.Storage.Pickers;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>Everything one can arrange, in parts. What this Fleet does not know yet is not offered.</summary>
public sealed partial class SettingsTabs : TabsPage, IPlace
{
    private static AppModel Model => MainWindow.Current.Model;

    public SettingsTabs() : base("Settings",
    [
        new("general", "General", () => true, () => 0, () => new SettingsPage(isUpdates: false)),
        new("notifications", "Notifications", () => Model.Has("notify"), () => 0, () => new NoticeSettings()),
        new("warnings", "Warnings", () => Model.Has("alerts"), () => 0, () => new LimitSettings()),
        new("backup", "Backup", () => Model.Has("backups"), () => 0, () => new BackupSettings()),
        new("updates", "Updates", () => true, () => 0, () => new SettingsPage(isUpdates: true)),
        new("helpers", "AI helpers", () => Model.Has("helpers"), () => 0, () => new HelperSettings()),
        new("fleet", "Fleet", () => Model.Has("settings"), () => 0, () => new FleetSettings()),
    ]) { }

    /// <summary>Nothing here has details: every line explains itself.</summary>
    FrameworkElement? IPlace.Details => null;
}

/// <summary>Whom Fleet tells when something happens, also while this app is closed.</summary>
internal sealed partial class NoticeSettings() : SettingsPart("notify")
{
    /// <summary>What became of a message that was sent to try it; empty when it arrived.</summary>
    private readonly Dictionary<string, string> results = [];

    private List<Feature.NoticeTarget> Targets => Features.Notices?.Targets ?? [];
    protected override string Print => $"{IsConnected} {string.Join('|', Targets.Select(t => $"{t.Id}{t.Shown}{string.Join(',', t.Events ?? [])}{results.GetValueOrDefault(t.Id, "-")}"))}";

    protected override void Make()
    {
        Rows.Section("Also tell");
        foreach (var target in Targets)
        {
            var result = results.GetValueOrDefault(target.Id);
            var attempt = Pane.Act("Try it", null, () => Try(target));
            var change = Pane.Act("Change", null, () => Edit(target));
            AutomationProperties.SetName(attempt, $"Try {target.Shown}");
            AutomationProperties.SetName(change, $"Change {target.Shown}");
            Rows.Row(target.Shown, Features.Notices!.About(target), SettingRows.Side(result is null ? null : new Note(result.Length == 0 ? "It arrived" : "Did not arrive", result.Length == 0 ? "InkText2" : "InkRed") { Margin = new Thickness(0, 0, 6, 0) }, attempt, change), string.IsNullOrEmpty(result) ? null : new Note(result, "InkRed"));
        }
        if (Targets.Count == 0) Rows.Row("Nobody yet", null, null);
        var add = Pane.Act("Add a place", null, () => Edit(null));
        add.IsEnabled = IsConnected;
        Rows.Foot(add);
        Rows.Remark("A chat channel or your own program gets a message, also while this app is closed. Notifications on this PC are under General");
    }

    private void Try(Feature.NoticeTarget target)
    {
        results.Remove(target.Id);
        Refresh();
        Model.Attempt(async () =>
        {
            if (Model.Client is not { } client) return;
            results[target.Id] = await client.TryNotice(target.Id) ?? "";
            Refresh();
        });
    }

    private async void Edit(Feature.NoticeTarget? target)
    {
        var answer = await Main.Present(new NoticeDialog(target, Features.Notices?.Events ?? []));
        if (target is not null) results.Remove(target.Id);
        if (answer != ContentDialogResult.Secondary || target is null) return;
        if (await Main.Confirm($"Tell {target.Shown} nothing more?", "Fleet forgets its address. To add it again you need that address.", "Remove")) Change("notify", (client, _) => client.RemoveNotice(target.Id));
    }
}

/// <summary>A place that gets messages, new or to change. The address there is, is never shown.</summary>
internal sealed partial class NoticeDialog : FormDialog
{
    private readonly Feature.NoticeTarget? target;
    private readonly IReadOnlyList<Feature.NoticeEvent> events;
    private readonly HashSet<string> chosen;
    private readonly TextBlock about = new() { Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None, Margin = new Thickness(0, 5, 0, 0) };
    private readonly CheckBox inside;
    private string kind, address = "";
    private bool isInside;

    public NoticeDialog(Feature.NoticeTarget? target, IReadOnlyList<Feature.NoticeEvent> events) : base(target is null ? "Add a place" : $"Change {target.Shown}", "", "Save", 440)
    {
        (this.target, this.events, kind, isInside) = (target, events, target?.Kind ?? "slack", target?.Internal == true);
        chosen = [.. target?.Events ?? ["offline", "job-failed", "alert"]];
        inside = Inputs.Tick("It is in my own network", isInside, on => { isInside = on; Check(); }, "Otherwise Fleet sends nothing to such an address");
        inside.Margin = new Thickness(0, 6, 0, 0);
        if (target is null) Form.Children.Add(Pane.Field("What it is", Fields.Switch([new() { Id = "slack", Title = "A chat channel" }, new() { Id = "webhook", Title = "My own program" }], kind, id => { kind = id; Explain(); Check(); }, "What it is")));
        else SecondaryButtonText = "Remove";
        var field = Fields.Text("", text => { address = text.Trim(); Check(); }, "Address", "https://…", isCode: true);
        Form.Children.Add(Pane.Field(target is null ? "Its address" : "Another address, if it has changed", new StackPanel { Children = { field, about, inside } }, above: target is null ? 16 : 0));
        var ticks = new StackPanel();
        foreach (var one in events) ticks.Children.Add(Inputs.Tick(one.Title, chosen.Contains(one.Id), on => { if (on) chosen.Add(one.Id); else chosen.Remove(one.Id); Check(); }));
        Form.Children.Add(Pane.Field("Tell it when", ticks, above: 16));
        Opened += (_, _) => field.Focus(FocusState.Programmatic);
        // Whoever has the address can write there, so it stays nowhere longer than it is needed.
        Closed += (_, _) => { address = ""; field.Text = ""; };
        Explain();
        Check();
    }

    private void Explain()
    {
        about.Text = kind == "slack" ? "The chat calls it an incoming webhook. Whoever has this address can write there, so Fleet never shows it again" : "Fleet sends what happened to this address";
        inside.Visibility = kind == "slack" ? Visibility.Collapsed : Visibility.Visible;
    }

    protected override bool Ready => chosen.Count > 0 && (address.Length == 0 ? target is not null : address.StartsWith("http", StringComparison.OrdinalIgnoreCase));

    protected override async Task Do(FleetClient client, bool yes)
    {
        await client.SaveNotice(new(target?.Id, kind, address.Length > 0 ? address : null, [.. events.Select(e => e.Id).Where(chosen.Contains)], isInside && kind != "slack"));
        await Main.Model.Features.Refresh(["notify"]);
    }
}

/// <summary>From where on a reading is worth a warning.</summary>
internal sealed partial class LimitSettings() : SettingsPart()
{
    private Feature.WarnLimits? before, now;
    private string problem = "";
    private Button? save;

    protected override string Print => $"{before} {problem}";

    public override void Come(object? what, bool isNew)
    {
        base.Come(what, isNew);
        // What somebody has begun to change is not taken away.
        if (now == before) _ = Read();
    }

    private async Task Read()
    {
        try
        {
            before = Model.IsDemo ? DemoFeatures.WarnLimits : Model.Client is { } client ? await client.WarnLimits() : throw new FleetError(0, "offline", "Connect to Fleet to do this");
            (now, problem) = (before, "");
        }
        catch (FleetError wrong) { problem = wrong.Message; }
        Refresh();
    }

    protected override void Make()
    {
        save = null;
        Rows.Section("Fleet warns from");
        if (now is not { } limits) { Rows.Row(problem.Length > 0 ? problem : "Asking Fleet", null, null); return; }
        Limit("Processor", "Short peaks do not count", limits.Cpu, set => now = now! with { Cpu = set(now.Cpu) });
        Limit("Memory", "Close to full makes a server slow", limits.Memory, set => now = now! with { Memory = set(now.Memory) });
        Limit("Disk", "A full disk stops programs", limits.Disk, set => now = now! with { Disk = set(now.Disk) });
        List<OfferChoice> times = [Time(0, "Never"), Time(1, "Every hour"), Time(6, "Every 6 hours"), Time(24, "Once a day")];
        if (!times.Exists(t => t.Id == Hours(limits.RepeatHours))) times.Add(Time(limits.RepeatHours, $"Every {limits.RepeatHours} hours"));
        Rows.Row("Say it again", "While the same problem goes on", Fields.List(times, Hours(limits.RepeatHours), id => { now = now! with { RepeatHours = double.Parse(id, CultureInfo.InvariantCulture) }; Check(); }, "Say it again"));
        Rows.Remark("The first number turns a server yellow, the second one red");
        save = Pane.Act("Save", null, Save, Main.PrimaryStyle);
        AutomationProperties.SetName(save, "Save the limits");
        Rows.Foot([.. problem.Length > 0 ? new FrameworkElement[] { new Note(problem, "InkRed") { VerticalAlignment = VerticalAlignment.Center } } : [], save]);
        Check();
    }

    private static string Hours(double hours) => hours.ToString(CultureInfo.InvariantCulture);
    private static OfferChoice Time(double hours, string title) => new() { Id = Hours(hours), Title = title };

    private void Limit(string title, string about, Feature.WarnLimit limit, Action<Func<Feature.WarnLimit, Feature.WarnLimit>> set)
    {
        FrameworkElement Number(double value, string name, Func<Feature.WarnLimit, int, Feature.WarnLimit> change)
        {
            var box = Fields.Number(value, number => { if (number is { } share) set(l => change(l, share)); Check(); }, $"{name} for {title}", 1, 100);
            box.MinWidth = 76;
            return SettingRows.Side(box, new TextBlock { Text = "%", Style = Paint.Style("Reading") });
        }
        Rows.Row(title, about, new StackPanel { Orientation = Orientation.Horizontal, Spacing = 18, Children = { Number(limit.Warning, "Warning", (l, share) => l with { Warning = share }), Number(limit.Critical, "Alarm", (l, share) => l with { Critical = share }) } });
    }

    private void Check() { if (save is not null) save.IsEnabled = now != before; }

    private void Save() => Model.Attempt(async () =>
    {
        if (Model.Client is not { } client || now is not { } limits || before is not { } old) return;
        try { await client.SaveWarnLimits(limits, old); }
        catch (FleetError wrong)
        {
            // Somebody else has changed them: they are shown as they are now.
            if (wrong.Code == "conflict") await Read();
            problem = wrong.Message;
            Refresh();
            return;
        }
        await Read();
    });
}

/// <summary>Copies of everything Fleet knows, so that a lost PC is no lost fleet.</summary>
internal sealed partial class BackupSettings() : SettingsPart("backups")
{
    private readonly Dictionary<string, TextBlock> abouts = [];
    private readonly Dictionary<string, string> contents = [];
    private readonly TextBlock next = new() { Style = Paint.Style("Reading") }, where = new() { Style = Paint.Style("Reading"), IsTextSelectionEnabled = true };
    private readonly Note problem = new(ink: "InkRed");
    private SettingRows files = new(isFirst: false);
    private ComboBox? every;
    private NumberBox? keep;
    private Border? keeps;
    private Button? make;
    private bool isBusy;
    private int counting;
    private string listed = "-";

    private Feature.BackupPlan Plan => Features.Backups?.Schedule ?? new("", 7, "");
    private List<Feature.Backup> Files => Features.Backups?.Backups ?? [];
    protected override string Print => $"{Features.Backups is null}";

    protected override void Make()
    {
        Rows.Section("Backups of Fleet");
        if (Features.Backups is null) { Rows.Row("This Fleet cannot tell about its backups yet", null, null); return; }
        every = Fields.List([new() { Id = "", Title = "Never" }, new() { Id = "day", Title = "Every day" }, new() { Id = "week", Title = "Every week" }], Plan.Every ?? "", often => { if (often != (Plan.Every ?? "")) Arrange(p => p with { Every = often }); }, "Make them by themselves");
        Rows.Row("Make them by themselves", null, every, next);
        keep = Fields.Number(Plan.Keep ?? 7, Keep, "Keep the newest", 1, 100);
        keeps = Rows.Row("Keep the newest", "Older ones that Fleet made are deleted", keep);
        var choose = Pane.Act("Choose", null, Pick);
        AutomationProperties.SetName(choose, "Choose the folder for backups");
        Rows.Row("Where", null, choose, new StackPanel { Children = { where, problem } });
        Rows.Remark("Whoever has such a file can sign in to your servers. Keep it as safe as a key");

        Rows.Section("What there is");
        (files, listed) = (new(isFirst: false), "-");
        Rows.Children.Add(files);
        make = Pane.Act("Back up now", null, Back, Main.PrimaryStyle);
        Rows.Foot(make);
        var words = Rows.Remark("");
        words.Inlines.Add(new Run { Text = "To restore one, run " });
        words.Inlines.Add(new Run { Text = "fleet config restore", FontFamily = (Microsoft.UI.Xaml.Media.FontFamily)Application.Current.Resources["Mono"] });
        words.Inlines.Add(new Run { Text = " and the file in a terminal. Fleet stops for it by itself" });
    }

    protected override void Fill()
    {
        if (every is null || keep is null || keeps is null || make is null) return;
        every.SelectedItem = every.Items.OfType<ComboBoxItem>().FirstOrDefault(i => (string)i.Tag == (Plan.Every ?? ""));
        next.Text = Plan.Next is { } at ? $"The next one comes {at.ToLocalTime().ToString("dddd", CultureInfo.CurrentCulture)} {at.ToLocalTime().ToString("t", CultureInfo.CurrentCulture)}" : "Servers, settings, keys and secrets, in one file";
        keeps.Visibility = string.IsNullOrEmpty(Plan.Every) ? Visibility.Collapsed : Visibility.Visible;
        if (counting == 0 && Plan.Keep is { } number) keep.Value = number;
        where.Text = string.IsNullOrEmpty(Plan.Folder) ? "In Fleet’s own folder" : Plan.Folder;
        problem.Text = Plan.Error ?? "";
        var goes = isBusy || Features.Backups?.Making == true;
        make.IsEnabled = !goes && IsConnected;
        ((TextBlock)make.Content).Text = goes ? "Making one" : "Back up now";
        AutomationProperties.SetName(make, goes ? "Making one" : "Back up now");
        ShowFiles();
    }

    private void ShowFiles()
    {
        var now = string.Join('|', Files.Select(f => $"{f.File}{f.Bytes}"));
        if (now != listed)
        {
            listed = now;
            abouts.Clear();
            files.Children.Clear();
            foreach (var file in Files) files.Row(When(file), null, SettingRows.Side(new TextBlock { Text = Numbers.Bytes(file.Bytes), Style = Paint.Style("Reading") }, More(file)), abouts[file.File] = new() { Style = Paint.Style("Reading") });
            if (Files.Count == 0) files.Row("None yet", null, null);
        }
        foreach (var (file, words) in abouts) words.Text = contents.GetValueOrDefault(file) ?? Path.GetFileName(file);
    }

    private static string When(Feature.Backup file) => file.Created.ToLocalTime().ToString("f", CultureInfo.CurrentCulture);

    private Button More(Feature.Backup file)
    {
        var menu = new MenuFlyout();
        void Add(string title, Action action) { var item = new MenuFlyoutItem { Text = title }; item.Click += (_, _) => action(); menu.Items.Add(item); }
        Add("What is in it", () => Look(file));
        // The selection of Explorer is an argument of its own kind: the quotes belong only around the path.
        Add("Show in File Explorer", () => { if (File.Exists(file.File)) Process.Start(new ProcessStartInfo("explorer.exe", $"/select,\"{file.File}\""))?.Dispose(); });
        menu.Items.Add(new MenuFlyoutSeparator());
        Add("Delete…", () => Remove(file));
        var more = new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE712", FontSize = 14 }, Flyout = menu };
        AutomationProperties.SetName(more, $"More for the backup from {When(file)}");
        return more;
    }

    private void Look(Feature.Backup file) => Model.Attempt(async () =>
    {
        if (Model.Client is not { } client) return;
        contents[file.File] = (await client.LookIntoBackup(file.File)).Words;
        Fill();
    });

    private async void Remove(Feature.Backup file)
    {
        if (await Main.Confirm("Delete this backup?", $"The one from {When(file)}. There is no way back", "Delete")) Change("backups", (client, _) => client.RemoveBackup(file.File));
    }

    private async void Pick()
    {
        if (await new FolderPicker(Main.AppWindow.Id) { CommitButtonText = "Choose" }.PickSingleFolderAsync() is { Path: var folder }) Arrange(p => p with { Folder = folder });
    }

    /// <summary>Only once nobody goes on counting.</summary>
    private async void Keep(int? number)
    {
        if (number is not { } count || count == Plan.Keep) return;
        var mine = ++counting;
        await Task.Delay(600);
        if (mine != counting) return;
        counting = 0;
        Arrange(p => p with { Keep = count });
    }

    private void Arrange(Func<Feature.BackupPlan, Feature.BackupPlan> change) => Change("backups", (client, _) =>
    {
        var plan = change(Plan);
        return client.ScheduleBackups(new(plan.Every ?? "", plan.Keep ?? 7, plan.Folder ?? ""));
    });

    private void Back()
    {
        isBusy = true;
        Fill();
        Model.Attempt(async () =>
        {
            try
            {
                if (Model.Client is not { } client) return;
                await client.MakeBackup();
                await Features.Refresh(["backups"]);
            }
            finally { isBusy = false; Fill(); }
        });
    }
}

/// <summary>Programs that write code or do chores, and whether they know how to use Fleet.</summary>
internal sealed partial class HelperSettings() : SettingsPart("helpers")
{
    protected override string Print => string.Join('|', Features.Helpers.Select(h => $"{h.Id}{h.Found}{h.State}{h.Error}"));

    protected override void Make()
    {
        List<Feature.Helper> here = [.. Features.Helpers.Where(h => h.Found || h.State != "none")], others = [.. Features.Helpers.Except(here)];
        Rows.Section("On this PC");
        foreach (var helper in here) Show(helper);
        if (here.Count == 0) Rows.Row("None of the programs Fleet knows was found on this PC", null, null);
        Rows.Remark("They get instructions for Fleet and then use it like you do on the command line, within the same rules. To limit one, give it an access of its own under Security");
        if (others.Count == 0) return;
        Rows.Section("Not found here");
        foreach (var helper in others) Show(helper);
    }

    private void Show(Feature.Helper helper)
    {
        var act = helper.State switch { "none" => Pane.Act("Teach it Fleet", null, () => Teach(helper, true)), "old" => Pane.Act("Teach it anew", null, () => Teach(helper, true)), _ => Pane.Act("Forget it", null, () => Teach(helper, false)) };
        act.IsEnabled = helper.State != "none" || helper.Found;
        // The same tag whatever it does, so that the focus stays with the program.
        act.Tag = helper.Id;
        AutomationProperties.SetName(act, $"{helper.Name}: {((TextBlock)act.Content).Text}");
        Rows.Row(helper.Name, helper.Words, act);
    }

    private void Teach(Feature.Helper helper, bool on) => Change("helpers", (client, yes) => client.Teach(helper.Id, on, yes));
}

/// <summary>What the controller itself can be told, with a sentence on each.</summary>
internal sealed partial class FleetSettings() : SettingsPart("settings")
{
    private readonly Dictionary<string, Action<Feature.Setting>> controls = [];
    private bool needsRestart;
    private Grid? later;

    // The values are not in it: they are filled in, also while somebody types.
    protected override string Print => $"{Model.Hello?.Version} {string.Join('|', Features.Settings.Select(s => $"{s.Key}{s.Title}{s.Help}{s.Kind}{s.Choices?.Count}"))}";

    protected override void Make()
    {
        controls.Clear();
        var words = Inputs.About("One change counts once Fleet has started again. It does so by itself after the next update or restart of this PC");
        Grid.SetColumn(words, 1);
        later = new Grid { Visibility = Visibility.Collapsed, Margin = new Thickness(0, 14, 0, 14), ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new StatusSign { Health = Health.Attention, VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 4, 0, 0) }, words } };
        Rows.Children.Add(later);
        if (Features.Settings.Count == 0)
        {
            Rows.Section("Fleet controller");
            Rows.Row("Version", null, new TextBlock { Text = Model.Hello?.Version ?? "Not connected", Style = Paint.Style("Reading") });
        }
        foreach (var section in Features.Settings.GroupBy(s => s.Section))
        {
            Rows.Section(section.Key);
            foreach (var setting in section) Rows.Row(setting.Title, setting.Help, Changer(setting));
        }
    }

    protected override void Fill()
    {
        foreach (var setting in Features.Settings) controls.GetValueOrDefault(setting.Key)?.Invoke(setting);
        if (later is not null) later.Visibility = needsRestart ? Visibility.Visible : Visibility.Collapsed;
    }

    private Feature.Setting? Now(string key) => Features.Settings.FirstOrDefault(s => s.Key == key);

    private void Set(string key, System.Text.Json.JsonElement value)
    {
        if (Now(key) is not { } setting || setting.Value.GetRawText() == value.GetRawText()) return;
        Change("settings", async (client, yes) => { if (await client.SaveSetting(Now(key) ?? setting, value, yes)) needsRestart = true; });
    }

    /// <summary>What fits the kind of its value.</summary>
    private FrameworkElement Changer(Feature.Setting setting)
    {
        var (key, title) = (setting.Key, setting.Title);
        switch (setting.Kind)
        {
            case "switch":
                var toggle = SettingRows.Toggle(title, setting.IsOn, on => Set(key, ManageJson.Value(on)));
                controls[key] = now => toggle.IsOn = now.IsOn;
                return toggle;
            case "choice":
                var list = Fields.List([.. (setting.Choices ?? []).Select(c => new OfferChoice { Id = c.Value, Title = c.Title })], setting.Text, value => Set(key, ManageJson.Value(value)), title);
                controls[key] = now => list.SelectedItem = list.Items.OfType<ComboBoxItem>().FirstOrDefault(i => (string)i.Tag == now.Text);
                return list;
            case "number":
                var turn = 0;
                var number = Fields.Number(setting.Number, async value =>
                {
                    if (value is not { } count || count == Now(key)?.Number) return;
                    // Only once nobody goes on counting.
                    var mine = ++turn;
                    await Task.Delay(600);
                    if (mine != turn) return;
                    turn = 0;
                    Set(key, ManageJson.Value(count));
                }, title, setting.Min ?? 0, setting.Max ?? 65535);
                controls[key] = now => { if (turn == 0) number.Value = now.Number; };
                return number;
            default:
                return Line(setting);
        }
    }

    /// <summary>A text counts once somebody says so, as half of it is wrong.</summary>
    private StackPanel Line(Feature.Setting setting)
    {
        var (key, known) = (setting.Key, setting.Text);
        Button save = null!;
        var box = Fields.Text(known, text => save.Visibility = text.Trim() == known ? Visibility.Collapsed : Visibility.Visible, setting.Title, isCode: true);
        void Save() { if (box.Text.Trim() is { Length: > 0 } text && text != known) Set(key, ManageJson.Value(text)); }
        save = Pane.Act("Save", null, Save);
        save.Visibility = Visibility.Collapsed;
        AutomationProperties.SetName(save, $"Save: {setting.Title}");
        box.Width = 170;
        box.PreviewKeyDown += (_, args) =>
        {
            if (args.Key == VirtualKey.Enter) Save(); else if (args.Key == VirtualKey.Escape && box.Text.Trim() != known) box.Text = known; else return;
            args.Handled = true;
        };
        controls[key] = now =>
        {
            if (now.Text == known) return;
            known = now.Text;
            box.Text = known;
            save.Visibility = Visibility.Collapsed;
        };
        return SettingRows.Side(save, box);
    }
}

/// <summary>What Fleet does by itself about old agents on the servers, at the end of the page about updates.</summary>
internal sealed partial class RoundRows : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly SettingRows rows = new(isFirst: false);
    private readonly ToggleSwitch toggle;
    private readonly Note why = new(), last = new();
    private bool filling;

    public RoundRows()
    {
        (Content, IsTabStop) = (rows, false);
        toggle = SettingRows.Toggle("Update them by themselves", false, on => { if (!filling) Switch(on); });
        rows.Section("Agents on your servers");
        rows.Row("Update them by themselves", null, toggle, new StackPanel { Children = { why, last } });
        Loaded += (_, _) => { main.Model.Features.PropertyChanged += Changed; Show(); };
        Unloaded += (_, _) => main.Model.Features.PropertyChanged -= Changed;
        Show();
    }

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (args.PropertyName == "agents") Show(); }

    private void Show()
    {
        var rounds = main.Model.Features.Rounds;
        Visibility = rounds is null ? Visibility.Collapsed : Visibility.Visible;
        if (rounds is null) return;
        filling = true;
        toggle.IsOn = rounds.Enabled;
        filling = false;
        why.Text = string.IsNullOrEmpty(rounds.Why) ? "Every hour Fleet brings old agents to its own version" : rounds.Why;
        last.Text = rounds.Last is { } round ? $"Last time {Wording.Ago(round.At, main.Model.Now)}: {round.Words}" : "";
    }

    private void Switch(bool on) => main.Model.Attempt(async () =>
    {
        try
        {
            if (main.Model.Client is not { } client) return;
            await client.SwitchAgentRounds(on);
            await main.Model.Features.Refresh(["agents"]);
        }
        finally { Show(); }
    });
}
