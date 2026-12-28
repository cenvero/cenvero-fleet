// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>Commands that Fleet keeps, to run them again on the servers one chooses.</summary>
public sealed partial class ScriptsView : FeaturePart
{
    /// <summary>What somebody types stays while the list is read again.</summary>
    private ScriptForm? form;

    public ScriptsView() : base("Scripts", new(
        new("title", "What it does", 220, 1, sorts: false), new("name", "Name", 220, right: true, leaves: 1, sorts: false)), "scripts") =>
        Sheet.Empty = Bars.Beginning("No scripts", "Save commands to run again on the servers you choose", Pane.Act("New script", null, Make));

    public override string? New => "New script";
    protected override string Purpose => "Commands you keep, to run them on servers you choose";
    public override void Make() => Fill(new ScriptForm(null, Close));

    protected override void Show() => Sheet.Show([.. Features.Scripts.Select(item =>
    {
        var ago = item.Changed is { } at ? Wording.Ago(at, Model.Now) : "–";
        return new SheetRow(item.Name, $"{item.Title} {item.Lines} {ago}", $"{item.Heading}, {item.Name}, {(item.Lines == 1 ? "1 line" : $"{item.Lines} lines")}, changed {ago}", () =>
            [Cell.Text(item.Heading, "InkText", strong: true), Cell.Tip(Cell.Text(item.Name, "InkText3", right: true, code: true), $"Changed {ago}")]);
    })]);

    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked)
    {
        if (Features.Scripts.FirstOrDefault(s => s.Name == picked) is not { } item) { form = null; return ("", "none", () => []); }
        if (form?.Script != item.Name) form = new(item, _ => { });
        var shown = form;
        shown.Look(item);
        return (item.Name, item.Name, () => [shown]);
    }
}

/// <summary>A script to write, and the servers to run it on. Only what is saved can run.</summary>
internal sealed partial class ScriptForm : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Action<string?> done;
    private readonly TextBlock heading = Pane.Title("New script");
    private readonly TextBox text;
    private readonly ServerPicker picker = new();
    private readonly Note first = new("Save it first", "InkText3", above: 6, isQuiet: true);
    private readonly Sending status = new();
    private readonly Button save;
    private readonly Button? run;
    private readonly bool isNew;
    private DateTimeOffset? read;
    /// <summary>As it was read, to notice what somebody else has changed.</summary>
    private string? before;
    private IReadOnlyList<string> servers = [];
    private string called = "";

    public ScriptForm(Feature.Script? item, Action<string?> done)
    {
        (this.done, isNew, called) = (done, item is null, item?.Name ?? "");
        text = Fields.Text("", _ => Check(), "Script text", isNew ? "echo hello" : "", isCode: true, isLong: true);
        (text.MinHeight, text.MaxHeight, text.IsEnabled) = (220, 420, isNew);
        save = Pane.Act("Save", null, Save, main.PrimaryStyle);
        save.KeyboardAccelerators.Add(new KeyboardAccelerator { Key = VirtualKey.S, Modifiers = VirtualKeyModifiers.Control });
        var all = new StackPanel { Children = { heading } };
        Content = all;
        if (item is null) all.Children.Add(Pane.Field("Name", Fields.Text("", name => { called = name.Trim(); Check(); }, "Name", "clean-up", isCode: true), above: 12));
        else
        {
            // This form stays while the window turns light or dark, so its colors are those of the theme and not chosen here.
            var name = new TextBlock { Text = item.Name, Style = Paint.Style("Code"), Opacity = 0.75, TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true };
            all.Children.Add(name);
        }
        all.Children.Add(Pane.Field("Script", text, above: 12));
        all.Children.Add(Pane.Acts(save, item is null ? Pane.Act("Cancel", null, () => done(null), "BareButton") : Pane.Act("Delete…", null, Delete, "GraveButton")));
        all.Children.Add(status);
        if (item is not null)
        {
            picker.Chosen += chosen => { servers = chosen; Check(); };
            run = Pane.Act("Run it there", null, Run);
            run.Margin = new Thickness(0, 10, 0, 0);
            all.Children.Add(Pane.Field("Run it on", new StackPanel { Children = { picker, run, first } }, above: 22));
        }
        Check();
    }

    /// <summary>The name of the script it is about.</summary>
    public string Script => called;

    /// <summary>The list has news about it. What somebody has begun to change is not taken away.</summary>
    public void Look(Feature.Script item)
    {
        heading.Text = item.Heading;
        if (item.Changed == read && before is not null || before is not null && Now != before) return;
        read = item.Changed;
        Read(item);
    }

    private string Now => text.Text.ReplaceLineEndings("\n");

    private async void Read(Feature.Script item)
    {
        try
        {
            var found = main.Model.IsDemo ? item.Text : main.Model.Client is { } client ? (await client.Script(item.Name)).Text : throw new FleetError(0, "offline", "Connect to Fleet to do this");
            if (before is not null && Now != before) return;
            if (found != original || before is null) Take(found ?? "");
            text.IsEnabled = true;
        }
        catch (FleetError wrong) { status.Say(wrong.Message); }
        Check();
    }

    /// <summary>The text as it is kept. A text box has its own ends of lines, so it is compared as the box says it.</summary>
    private void Take(string kept)
    {
        (before, original) = (null, kept);
        text.Text = kept.ReplaceLineEndings("\r");
        before = Now;
    }

    /// <summary>The same with the ends of its lines, as the daemon knows it.</summary>
    private string? original;

    private void Check()
    {
        if (save is null) return; // still being made
        status.Forget();
        var isSaved = !isNew && before is not null && Now == before;
        save.IsEnabled = text.IsEnabled && called.Length > 0 && !called.StartsWith('-') && Now.Trim().Length > 0 && !isSaved;
        if (run is null) return;
        run.IsEnabled = isSaved && servers.Count > 0 && main.Model.Runner.Phase != Phase.Running;
        first.Visibility = !isSaved && before is not null ? Visibility.Visible : Visibility.Collapsed;
    }

    private async void Save()
    {
        var (name, source) = (called, Now);
        if (!await status.Send(this, async (client, _) =>
        {
            await client.SaveScript(name, source, isNew ? null : original);
            (original, before) = (source, source);
            await main.Model.Features.Refresh(["scripts"]);
        })) return;
        Check();
        main.Model.Notice = new("The script is saved");
        done(name);
    }

    private async void Delete()
    {
        if (!await main.Confirm($"Delete {called}?", "What it has done on servers stays.", "Delete")) return;
        await status.Send(this, async (client, _) => { await client.RemoveScript(called); await main.Model.Features.Refresh(["scripts"]); });
    }

    private async void Run()
    {
        var (name, places) = (called, servers);
        var started = "";
        if (!await status.Send(this, async (client, yes) => started = await client.RunScript(name, places, yes), Wording.Where(places, main.Model.Servers)) || main.Model.Client is not { } now) return;
        main.Model.Runner.Watch(now, started, name, places);
        main.Go("run");
    }
}
