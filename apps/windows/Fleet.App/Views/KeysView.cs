// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Whether the key with which Fleet signs in is safe, and the servers where something is odd with it.</summary>
public sealed partial class KeysView : FeaturePart
{
    private readonly ContentControl words = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private Feature.KeyPlan? plan;
    private string planned = "", shown = "";
    private bool isWhole;

    public KeysView() : base("Servers and their key", new(new("server", "Server", 160, 1, sorts: false), new("knows", "Knows", 210, right: true, sorts: false)), "keys")
    {
        Sheet.Above = words;
        Sheet.Opened += name => Main.Open(name);
    }

    // What there is to say is about the key, not about one of the servers.
    public override bool HasDetails => false;
    public override void Redraw() { shown = ""; base.Redraw(); }
    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked) => ("", "none", () => []);

    /// <summary>Shows the kind and the fingerprint of the key, too.</summary>
    internal void Tell(bool whole) { isWhole = whole; Show(); }

    protected override void Show()
    {
        var (key, all) = (Features.Keys?.SignIn, Features.Keys?.Servers ?? []);
        List<Feature.KeyHolder> odd = [.. all.Where(s => s.State != "current")];
        Plan(key?.Fingerprint ?? "");
        var known = all.Count == 0 ? "Every server you add learns it" : odd.Count == 0 ? "Every server knows it" : all.Count == odd.Count ? "" : all.Count - odd.Count == 1 ? "The other server knows it" : $"The other {all.Count - odd.Count} servers know it";
        var now = $"{key} {plan?.CanMove} {isWhole} {known} {odd.Count}";
        if (now != shown) { shown = now; words.Content = About(key, known, odd.Count > 0); }
        Sheet.Show([.. odd.Select(holder =>
        {
            var (state, old) = (holder.State switch { "old" => "Only the key from before", "moving" => "Is getting the new kind of key", "own" => "A key of its own", var other => Fields.Capital(other) }, holder.State == "old");
            return new SheetRow(holder.Server, state, $"{holder.Server}, {state}", () => [Cell.Named(holder.State == "moving" ? new StatusSign { State = JobState.Running } : new StatusSign { Health = old ? Health.Attention : Health.Ok }, holder.Server), Cell.Text(state, old ? "InkAmber" : "InkText2", right: true)]);
        })]);
    }

    /// <summary>What a new key would mean, asked once for each key.</summary>
    private async void Plan(string key)
    {
        if (planned == key || Model.Client is not { } client) return;
        planned = key;
        try { plan = await client.KeyPlan(); Refresh(); }
        catch (FleetError) { planned = ""; }
    }

    private StackPanel About(Feature.Key? key, string known, bool hasOdd)
    {
        var said = Pane.Words(key is null ? "Look into the settings whether the Fleet controller runs" : $"With it Fleet signs in to your servers, and only this PC has it. {(key.PostQuantum ? "Not even a quantum computer could break it" : "A quantum computer could break this kind one day")}");
        said.Margin = new Thickness(0, 4, 0, 0);
        var all = new StackPanel
        {
            Margin = new Thickness(32, 22, 32, 20), MaxWidth = 560, HorizontalAlignment = HorizontalAlignment.Left,
            Children = { new TextBlock { Text = key is null ? "Fleet could not read its keys" : key.PostQuantum ? "Your key is safe" : "Your key could be safer", Style = Paint.Style("Sentence"), FontSize = 22, LineHeight = 28 }, said },
        };
        AutomationProperties.SetHeadingLevel(all.Children[0], Microsoft.UI.Xaml.Automation.Peers.AutomationHeadingLevel.Level2);
        if (key is not null)
        {
            var renew = Pane.Act("Make a new key", null, () => _ = Main.Present(new KeyDialog(isMove: false)));
            ToolTipService.SetToolTip(renew, "If somebody could have seen the present one, or once a year");
            var acts = Pane.Acts(plan?.CanMove == true ? Pane.Act(key.PostQuantum ? "Finish the change of the key" : "Change to a quantum-safe key", null, () => _ = Main.Present(new KeyDialog(isMove: true)), Main.PrimaryStyle) : null, renew, Pane.Act(isWhole ? "Less" : "Details", null, () => Tell(!isWhole), "BareButton"));
            acts.Margin = new Thickness(0, 16, 0, 0);
            all.Children.Add(acts);
        }
        if (key is not null && isWhole)
        {
            var facts = Pane.Pairs([("Since", key.Since is { } since ? Wording.Day(since) : "", false), ("Kind", key.Algorithm, true), ("Fingerprint", key.Fingerprint, true)]);
            facts.Margin = new Thickness(0, 16, 0, 0);
            all.Children.Add(facts);
            all.Children.Add(Pane.Acts(Inputs.Copy(key.Fingerprint, "Copy the fingerprint")));
        }
        if (known.Length > 0) all.Children.Add(new TextBlock { Text = known, Style = Paint.Style("Reading"), Foreground = Paint.Brush("InkText3"), Margin = new Thickness(0, 20, 0, hasOdd ? 0 : 6) });
        return all;
    }
}

/// <summary>Changes the key on all servers, after it has said what that means.</summary>
internal sealed partial class KeyDialog : FormDialog
{
    private static readonly (string, string)[] Stages = [("check", "Asking every server"), ("spread", "Bringing the new key"), ("prove", "Signing in with it"), ("switch", "Changing over"), ("clean", "Taking the old key away")];
    private readonly bool isMove;
    private readonly StackPanel outlook = new() { Spacing = 8, Margin = new Thickness(0, 14, 0, 0) };
    private readonly StepList steps = new() { MinHeight = 150 };
    private Feature.KeyPlan? plan;
    private bool leavesOut;
    private string rest = "";

    public KeyDialog(bool isMove) : base(isMove ? "Change to a quantum-safe key" : "Make a new key",
        "Every server gets the new key first. Only when Fleet could sign in everywhere with it, the old one is taken away. If anything goes wrong before, the old key simply stays", isMove ? "Change the key" : "Make the new key")
    {
        this.isMove = isMove;
        Form.Children.Add(outlook);
        outlook.Children.Add(Inputs.About("Asking what this would mean"));
        Check();
        Ask();
    }

    protected override bool Ready => plan is { } now && now.Blockers is null or { Count: 0 } && (now.Offline is null or { Count: 0 } || !isMove && leavesOut);

    private async void Ask()
    {
        try
        {
            if (Main.Model.IsDemo) plan = new() { Offline = ["backup-01"], Own = ["stage-win"] };
            else if (Main.Model.Client is { } client) plan = await client.KeyPlan();
        }
        catch (FleetError problem) { outlook.Children.Clear(); outlook.Children.Add(new Note(problem.Message, "InkRed")); return; }
        if (plan is not { } now) return;
        outlook.Children.Clear();
        if (now.Interrupted) outlook.Children.Add(new Note("The last change did not end. It is finished first", "InkAmber"));
        if (now.Moving) outlook.Children.Add(new Note("Some servers are getting the new kind of key right now", "InkAmber"));
        foreach (var blocker in now.Blockers ?? []) outlook.Children.Add(new Note(blocker, "InkRed"));
        if (now.Offline is { Count: > 0 } away)
        {
            var one = away.Count == 1;
            outlook.Children.Add(new Note($"{string.Join(", ", away)} {(one ? "does" : "do")} not answer right now", "InkAmber"));
            if (!isMove) outlook.Children.Add(Inputs.Tick($"Go on without {(one ? "it" : "them")}. The new key follows once {(one ? "it is" : "they are")} back", false, on => { leavesOut = on; Check(); }));
        }
        if (now.Own is { Count: > 0 } own) outlook.Children.Add(Inputs.About($"{string.Join(", ", own)} {(own.Count == 1 ? "has a key of its own" : "have keys of their own")}, which {(own.Count == 1 ? "stays" : "stay")}"));
        Check();
    }

    protected override async Task Do(FleetClient client, bool yes)
    {
        var id = await client.ChangeKey(isMove, leavesOut);
        steps.Plan(Stages);
        var goesBack = false;
        Show(steps, isMove ? "Change to a quantum-safe key" : "Make a new key", "Close");
        try
        {
            await client.Steps("/api/app/keys/stream", id, step =>
            {
                if (step.Stage == "back" && !goesBack) { goesBack = true; steps.Fail(); steps.Append("back", "Going back to the old key"); }
                steps.Show(step.Stage, step.State, step.Summary, isAlone: goesBack);
            });
        }
        catch (FleetError problem)
        {
            steps.Fail();
            await Main.Model.Features.Refresh(["keys"]);
            // Everything that could be done was done, only not on all servers.
            if (problem.Code != "partial") throw;
            rest = problem.Message;
        }
        await Main.Model.Features.Refresh(["keys"]);
    }

    protected override bool Done()
    {
        if (rest.Length > 0) Status.Say(rest, "InkAmber"); else Status.Say("Done. Fleet signs in with the new key", "InkText");
        return false;
    }
}

/// <summary>Who did what with Fleet, on the command line, too.</summary>
public sealed partial class LogView : FeaturePart
{
    private static readonly (string Id, string Title)[] Kinds = [("", "Everything"), ("access", "Access"), ("exec", "Commands"), ("playbook", "Playbooks"), ("transfer", "Files"), ("service", "Services"), ("deploy", "Deploys"), ("config", "Settings")];
    private readonly TextBox words;
    private readonly Button prove, earlier;
    private readonly StatusSign busy = new() { State = JobState.Running, Visibility = Visibility.Collapsed };
    private readonly ContentControl verdict = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly Note problem = new(ink: "InkRed") { Margin = new Thickness(32, 10, 32, 10) };
    private readonly List<Feature.LogEntry> entries = [];
    private string kind = "", next = "";
    private int asking;
    private bool hasRead;

    public LogView() : base("Entries", new(new("time", "Time", 150, sorts: false), new("who", "Who", 120, 0.4, leaves: 1, sorts: false), new("what", "What", 170, 1, sorts: false), new("server", "Server", 100, right: true, leaves: 2, sorts: false)), "log")
    {
        words = Fields.Text("", _ => Read(isMore: false, isTyping: true), "Search the log", "Search who, what or where");
        words.Width = 250;
        var filter = Fields.List([.. Kinds.Select(k => new OfferChoice { Id = k.Id, Title = k.Title })], "", id => { kind = id; Read(isMore: false); }, "Kind");
        prove = Pane.Act("Check the log", null, Prove);
        ToolTipService.SetToolTip(prove, "Whether somebody has changed or removed entries");
        prove.HorizontalAlignment = HorizontalAlignment.Right;
        var bar = new Grid { Height = 60, Padding = new Thickness(32, 0, 24, 0), Children = { new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8, VerticalAlignment = VerticalAlignment.Center, Children = { words, filter, busy } }, prove } };
        earlier = Pane.Act("Earlier entries", null, () => Read(isMore: true), "BareButton");
        (earlier.Margin, earlier.HorizontalAlignment, earlier.Visibility) = (new Thickness(9, 6, 0, 10), HorizontalAlignment.Left, Visibility.Collapsed);
        // The bar and the verdict stay where they are, whatever is scrolled.
        var list = Sheet;
        Content = null;
        foreach (var (item, row) in new (FrameworkElement, int)[] { (verdict, 1), (problem, 2), (list, 3), (earlier, 4) }) Grid.SetRow(item, row);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition { Height = GridLength.Auto }, new RowDefinition { Height = GridLength.Auto }, new RowDefinition(), new RowDefinition { Height = GridLength.Auto } }, Children = { bar, verdict, problem, list, earlier } };
    }

    public override void Come(object? what, bool isNew)
    {
        base.Come(what, isNew);
        if (!hasRead) Read(isMore: false);
    }

    protected override void Show()
    {
        var some = words.Text.Length > 0 || kind.Length > 0;
        Sheet.Empty = asking > 0 && !hasRead || problem.Text.Length > 0 ? null : Bars.Beginning(some ? "Nothing fits" : "No entries yet", some ? "Try fewer words or another kind" : "Everything somebody does with Fleet is written down here");
        Sheet.Show([.. entries.Select(entry =>
        {
            var (at, who) = ($"{Wording.Day(entry.At)}, {entry.At.ToLocalTime().ToString("T", System.Globalization.CultureInfo.CurrentCulture)}", Wording.Who(entry.Who, isShort: true));
            return new SheetRow(entry.Id, entry.Id, $"{entry.Action}, {Wording.Who(entry.Who)}, {entry.Server}, {at}", () => [Cell.Text(at, "InkText3"), Cell.Text(who, "InkText"), Cell.Text(entry.Action, "InkText", strong: true), Cell.Text(entry.Server ?? "–", right: true)]);
        })]);
    }

    private async void Read(bool isMore, bool isTyping = false)
    {
        var mine = ++asking;
        if (isTyping) { await Task.Delay(250); if (mine != asking) return; }
        busy.Visibility = Visibility.Visible;
        problem.Text = "";
        try
        {
            Feature.LogPage page;
            if (Model.IsDemo) page = new([.. DemoFeatures.LogEntries.Where(e => (kind.Length == 0 || e.Kind == kind) && $"{e.Who} {e.Action} {e.Server}".Contains(words.Text.Trim(), StringComparison.OrdinalIgnoreCase))], false, null);
            else if (Model.Client is { } client) page = await client.Log(words.Text.Trim(), kind, isMore ? next : null);
            else return;
            if (mine != asking) return;
            if (!isMore) entries.Clear();
            var there = entries.Select(e => e.Id).ToHashSet();
            entries.AddRange((page.Entries ?? []).Where(e => there.Add(e.Id)));
            next = page.More ? page.Next ?? "" : "";
            hasRead = true;
        }
        catch (FleetError refused) { if (mine != asking) return; problem.Text = refused.Message; }
        busy.Visibility = Visibility.Collapsed;
        earlier.Visibility = next.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        Refresh();
    }

    private void Prove() => Model.Attempt(async () =>
    {
        Feature.LogProof proof;
        prove.IsEnabled = false;
        try
        {
            if (Model.IsDemo) proof = new(true, true, 1204, 0, null);
            else if (Model.Client is { } client) proof = await client.ProveLog();
            else return;
        }
        finally { prove.IsEnabled = true; }
        var said = !proof.Supported ? "This log is not sealed, so nobody can tell" : proof.Intact ? $"Nobody has changed the log. {proof.Entries ?? 0} entries checked" : proof.Problems is [var first, ..] ? first : "Entries have been changed or removed";
        var more = proof.Unchecked is > 0 and var old ? $"{old} are from before Fleet sealed them" : "";
        var isBad = proof is { Supported: true, Intact: false };
        verdict.Content = isBad ? Bars.Banner(said, more, Pane.Act("Close", null, () => verdict.Content = null, "BareButton")) : new Border { Child = Bars.Head(said, more, Pane.Act("Close", null, () => verdict.Content = null, "BareButton")) };
    });

    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked)
    {
        if (entries.Find(e => e.Id == picked) is not { } entry) return ("", "none", () => []);
        return (entry.Id, entry.Id, () =>
        [
            new Border { Margin = new Thickness(0, 0, 0, 12), Child = Pane.Title(entry.Action) },
            Pane.Part(null, Pane.Pairs([("Who", Wording.Who(entry.Who), false), ("Server", entry.Server ?? "", false), ("What", entry.Target ?? "", true), ("Time", entry.At.ToLocalTime().ToString("f", System.Globalization.CultureInfo.CurrentCulture), false)])),
            string.IsNullOrEmpty(entry.Detail) ? null : Pane.Part("As it was written down", Pane.Code(entry.Detail)),
        ]);
    }
}
