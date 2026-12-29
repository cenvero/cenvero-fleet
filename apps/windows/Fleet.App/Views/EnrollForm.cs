// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using System.Globalization;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>
/// Adds a server that Fleet cannot reach: it gets a code and then connects to Fleet by itself, out
/// through its firewall. The dialog around it has the buttons and asks here what they do next.
/// </summary>
internal sealed partial class EnrollForm : UserControl
{
    internal const string Intro = "The server connects to this PC by itself. So nothing has to be opened in its firewall, but it has to find this PC";
    /// <summary>What to do with the line. Without one there is only the way for a computer that has the agent already.</summary>
    public string About => string.IsNullOrEmpty(given?.Line) ? "The server needs the agent of Fleet already. Put the code into the file that is named here, then run this there" : $"Paste this into a terminal on {given.Server}. It asks for the code";

    private readonly MainWindow main = MainWindow.Current;
    private readonly Action changed;
    private readonly Func<string, TagSet> tags;
    private readonly Action<FleetError> apart;
    private readonly ContentControl holder = new() { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch };
    private readonly Sending status = new(asksHere: true);
    private readonly TextBox name, address;
    private Feature.Enrollment? given;
    private bool asks, hasArrived;

    /// <summary>Tags are those of the group that is chosen beside it, and apart is told when they cannot be set.</summary>
    public EnrollForm(Action changed, Func<string, TagSet> tags, Action<FleetError> apart)
    {
        (this.changed, this.tags, this.apart) = (changed, tags, apart);
        IsTabStop = false;
        name = Fields.Text("", _ => Typed(), "Name", "shop-pc");
        address = Fields.Text(Known?.Addresses is [var first, ..] ? first : "", _ => Typed(), "Where it finds this PC", "fleet.example.com", isCode: true);
        holder.Content = Form();
        Content = new StackPanel { Children = { holder, status } };
        status.Asks += now => { asks = now; changed(); };
        Loaded += (_, _) => { main.Model.Features.PropertyChanged += News; name.Focus(FocusState.Programmatic); };
        // The code is nowhere else, so it is not kept longer than it is shown.
        Unloaded += (_, _) => { main.Model.Features.PropertyChanged -= News; given = null; holder.Content = null; };
    }

    private Feature.Enrolling? Known => main.Model.Features.Enrolling;
    internal Feature.Enrollment? Given => given;
    public bool IsBusy => status.IsBusy;
    public bool HasCode => given is not null;
    public bool HasArrived => hasArrived;
    public string Server => given?.Server ?? name.Text.Trim();
    /// <summary>What the main button does; empty while there is nothing but to wait.</summary>
    public string Next => hasArrived ? $"Open {Server}" : HasCode ? "" : asks ? "Make the code all the same" : "Make the code";
    public bool CanGoOn => hasArrived || !HasCode && !status.IsBusy && name.Text.Trim() is { Length: > 0 } called && !called.StartsWith('-') && address.Text.Trim().Length > 0;

    private void Typed() { status.Forget(); changed(); }

    private StackPanel Form()
    {
        var where = Pane.Field("Where it finds this PC", address);
        Grid.SetColumn(where, 1);
        var form = new StackPanel { Margin = new Thickness(0, 16, 0, 0), Children = { new Grid { ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(170) }, new ColumnDefinition() }, Children = { Pane.Field("Name", name), where } } } };
        if (Known?.Addresses is { Count: > 1 } others)
        {
            var some = new FlowPanel { Gap = 6, Margin = new Thickness(182, 8, 0, 0) };
            foreach (var one in others.Take(5))
            {
                var pick = Pane.Act(one, null, () => address.Text = one, "SoftButton");
                AutomationProperties.SetName(pick, $"This PC is {one}");
                some.Children.Add(pick);
            }
            form.Children.Add(some);
        }
        if (Known?.Listening == false) form.Children.Add(Warned("Fleet does not accept such connections yet. Allow it under Settings, Fleet, “Where servers that call home reach Fleet”"));
        return form;
    }

    private static Grid Warned(string text)
    {
        var words = Inputs.About(text);
        Grid.SetColumn(words, 1);
        return new Grid { Margin = new Thickness(0, 14, 0, 0), ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new StatusSign { Health = Health.Attention, VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 4, 0, 0) }, words } };
    }

    /// <summary>Has the code made, with a question when the server was here before.</summary>
    public async Task Begin()
    {
        if (!CanGoOn) return;
        string called = name.Text.Trim(), place = address.Text.Trim();
        Feature.Enrollment? made = null;
        var sending = status.Send(holder, async (_, yes) =>
        {
            made = await main.Model.Registry!.EnrollInto(called, place, yes, tags(called), apart);
            await main.Model.Features.Refresh(["enroll"]);
        }, worksAlone: true);
        changed();
        if (await sending && made is not null) Present(made); else changed();
    }

    /// <summary>For the test: as somebody fills it in.</summary>
    internal void Fill(string called, string place) => (name.Text, address.Text) = (called, place);

    /// <summary>The line and the code, once and never again.</summary>
    internal void Present(Feature.Enrollment enrollment)
    {
        given = enrollment;
        hasArrived = false;
        var line = new TextBlock { Text = enrollment.Paste, Style = Paint.Style("Code"), TextWrapping = TextWrapping.Wrap, MaxLines = 4, TextTrimming = TextTrimming.CharacterEllipsis, IsTextSelectionEnabled = true };
        AutomationProperties.SetName(line, "The line for the server");
        var copyLine = Inputs.Copy(enrollment.Paste, "Copy", "AccentButton");
        AutomationProperties.SetName(copyLine, "Copy the line");
        copyLine.VerticalAlignment = VerticalAlignment.Top;
        copyLine.Loaded += (_, _) => copyLine.Focus(FocusState.Programmatic);
        Grid.SetColumn(copyLine, 1);
        var code = new TextBlock { Text = enrollment.Code, Style = Paint.Style("Code"), FontSize = 15, LineHeight = 22, TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true, VerticalAlignment = VerticalAlignment.Center };
        AutomationProperties.SetName(code, "The code");
        var copyCode = Inputs.Copy(enrollment.Code, "Copy", isSecret: true);
        AutomationProperties.SetName(copyCode, "Copy the code");
        copyCode.VerticalAlignment = VerticalAlignment.Top;
        Grid.SetColumn(copyCode, 1);
        var until = Inputs.About($"Waits for {enrollment.Server} until {Clock(enrollment.Until)}. Fleet shows the code only this once");
        Grid.SetColumn(until, 1);
        static Border Box(FrameworkElement what, Button copy) => new() { Style = Paint.Style("FieldBox"), Child = new Grid { ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { what, copy } } };
        var all = new StackPanel
        {
            Margin = new Thickness(0, 14, 0, 0),
            Children =
            {
                Box(line, copyLine), Pane.Field("Code", Box(code, copyCode), above: 14),
                new Grid { Margin = new Thickness(0, 16, 0, 0), ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new StatusSign { State = JobState.Running, VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 4, 0, 0) }, until } },
            },
        };
        if (!string.IsNullOrEmpty(enrollment.Note)) all.Children.Add(Inputs.About(Fields.Capital(enrollment.Note), above: 10));
        if (!string.IsNullOrEmpty(enrollment.Script)) all.Children.Add(Unfold("What the line does", enrollment.Script));
        holder.Content = all;
        News(null, new PropertyChangedEventArgs("enroll"));
        changed();
    }

    private string Clock(DateTimeOffset at)
    {
        at = at.ToLocalTime();
        var (days, clock) = ((at.Date - main.Model.Now.ToLocalTime().Date).Days, at.ToString("t", CultureInfo.CurrentCulture));
        return days <= 0 ? clock : days == 1 ? $"tomorrow, {clock}" : $"{Wording.Day(at)}, {clock}";
    }

    /// <summary>Technical text that is closed at first.</summary>
    private static StackPanel Unfold(string title, string text)
    {
        var details = ServerMenu.Details(text);
        details.Margin = new Thickness(0, 10, 0, 0);
        if (details.Children[0] is HyperlinkButton link)
        {
            link.Content = title;
            link.Click += (_, _) => { if (details.Children[1].Visibility == Visibility.Collapsed) link.Content = title; };
        }
        return details;
    }

    /// <summary>The server has connected, or something else is known about those that do.</summary>
    private void News(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName != "enroll" || given is null || hasArrived || Known?.HasArrived(given.Server) != true) return;
        hasArrived = true;
        var words = new TextBlock { Text = $"{given.Server} has connected", Style = Paint.Style("RowName") };
        AutomationProperties.SetLiveSetting(words, Microsoft.UI.Xaml.Automation.Peers.AutomationLiveSetting.Assertive);
        Grid.SetColumn(words, 1);
        holder.Content = new Grid { Margin = new Thickness(0, 14, 0, 0), ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new StatusSign { State = JobState.Done }, words } };
        changed();
    }
}
