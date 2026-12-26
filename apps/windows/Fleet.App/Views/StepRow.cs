// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Fleet.Core.Books;
using Problem = Fleet.Core.Books.Problem;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Shapes;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>
/// A step on the path while the playbook is changed. A click opens its form below it. It can be
/// dragged, and moved with Alt and the arrow keys.
/// </summary>
internal sealed partial class StepRow : UserControl
{
    private readonly BookEditorView owner;
    private readonly TextBlock title = new() { Style = Paint.Style("Name") }, summary = new() { Style = Paint.Style("Reading"), TextWrapping = TextWrapping.NoWrap, TextTrimming = TextTrimming.CharacterEllipsis };
    private readonly Button head = new() { Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch, VerticalContentAlignment = VerticalAlignment.Center, Padding = new Thickness(12, 0, 8, 0), Margin = new Thickness(-12, 0, 0, 0) };
    private readonly StackPanel form = new() { Spacing = 24, Margin = new Thickness(80, 4, 0, 30), Visibility = Visibility.Collapsed };
    private readonly Dictionary<string, FieldError> errors = [];
    private readonly Grid above = new(), below = new();
    private string shape = "";
    private bool showsOptions;

    public StepRow(BookEditorView owner, StepDraft step)
    {
        (this.owner, Step) = (owner, step);
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 2, Children = { title, summary } };
        Grid.SetColumn(words, 1);
        var row = Base(step.Kind, isLast: true);
        row.Children.Add(words);
        var grip = new FontIcon { Glyph = "\uE76F", FontSize = 14, Foreground = Paint.Brush("InkText3"), VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(grip, 2);
        row.Children.Add(grip);
        head.Content = row;
        head.Click += (_, _) => IsOpen = !IsOpen;
        var more = new Button { Content = new FontIcon { Glyph = "\uE712", FontSize = 14 }, Style = Paint.Style("QuietButton"), Width = 42, Height = 42, HorizontalContentAlignment = HorizontalAlignment.Center, VerticalContentAlignment = VerticalAlignment.Center, Flyout = Menu() };
        AutomationProperties.SetName(more, "More for this step");
        Grid.SetColumn(more, 1);
        var top = new Grid { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { head, more } };
        // The path goes on below, also past an open form.
        below.Children.Add(new Rectangle { Width = 2, HorizontalAlignment = HorizontalAlignment.Left, Margin = new Thickness(27, 76, 0, 0), Fill = Paint.Brush("StepLine") });
        above.Children.Add(new Rectangle { Width = 2, Height = 20, HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(27, 0, 0, 0), Fill = Paint.Brush("StepLine") });
        Content = new Grid { Children = { below, above, new StackPanel { Children = { top, form } } } };
        KeyDown += Key;
        Refresh();
    }

    public StepDraft Step { get; }

    public bool IsOpen
    {
        get;
        set
        {
            field = value;
            if (value) owner.Opened(this);
            Refresh();
        }
    }

    /// <summary>The sign and the line of a step; what it is comes into the second column, more into the third.</summary>
    public static Grid Base(string kind, bool isLast)
    {
        var row = new Grid { Height = (double)Application.Current.Resources["StepHeight"], ColumnSpacing = 24, ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(56) }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        if (!isLast) row.Children.Add(new Rectangle { Width = 2, HorizontalAlignment = HorizontalAlignment.Center, Margin = new Thickness(0, 76, 0, -20), Fill = Paint.Brush("StepLine") });
        row.Children.Add(new KindSign { Kind = kind, Size = 56 });
        return row;
    }

    public void SetPlace(bool isFirst, bool isLast) => (above.Visibility, below.Visibility) = (isFirst ? Visibility.Collapsed : Visibility.Visible, isLast ? Visibility.Collapsed : Visibility.Visible);

    private MenuFlyout Menu()
    {
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedRight };
        void Add(string text, string glyph, Action action, string keys = "")
        {
            var item = new MenuFlyoutItem { Text = text, Icon = new FontIcon { Glyph = glyph }, KeyboardAcceleratorTextOverride = keys };
            item.Click += (_, _) => action();
            menu.Items.Add(item);
        }
        Add("Move up", "\uE70E", () => owner.Move(this, -1), "Alt+Up");
        Add("Move down", "\uE70D", () => owner.Move(this, 1), "Alt+Down");
        Add("Repeat below", "\uE8C8", () => owner.Repeat(this));
        menu.Items.Add(new MenuFlyoutSeparator());
        Add("Remove", "\uE74D", () => owner.Remove(this));
        return menu;
    }

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        if (!Microsoft.UI.Input.InputKeyboardSource.GetKeyStateForCurrentThread(VirtualKey.Menu).HasFlag(global::Windows.UI.Core.CoreVirtualKeyStates.Down) || args.Key is not (VirtualKey.Up or VirtualKey.Down)) return;
        owner.Move(this, args.Key == VirtualKey.Up ? -1 : 1);
        args.Handled = true;
    }

    /// <summary>Its words again; the form is only made anew when other questions belong into it, so that typing is never interrupted.</summary>
    public void Refresh()
    {
        var editor = owner.Editor;
        (title.Text, summary.Text) = (Step.Name, editor.Summary(Step));
        AutomationProperties.SetName(head, $"Step {editor.Steps.ToList().IndexOf(Step) + 1}: {Step.Name}. {summary.Text}");
        AutomationProperties.SetItemStatus(head, IsOpen ? "Open" : "Closed");
        form.Visibility = IsOpen ? Visibility.Visible : Visibility.Collapsed;
        if (!IsOpen) { form.Children.Clear(); shape = ""; return; }
        var parts = editor.Form(Step);
        var now = string.Join(' ', parts.Select(p => p.Group is null ? p.Fields[0].Id : editor.Picked(Step, p).Id)) + showsOptions + (showsOptions ? string.Join(' ', editor.Earlier(Step)) : "");
        if (now != shape) Build(parts);
        shape = now;
    }

    private void Build(IReadOnlyList<FormPart> parts)
    {
        var editor = owner.Editor;
        form.Children.Clear();
        errors.Clear();
        foreach (var part in parts)
        {
            if (part.Group is null) { if (showsOptions || !IsExtra(part.Fields[0])) Add(part.Fields[0], isOption: false); continue; }
            var picked = editor.Picked(Step, part);
            var choice = Fields.Choice([.. part.Fields.Select(f => new OfferChoice { Id = f.Id, Title = f.Title })], picked.Id, id =>
            {
                editor.Pick(Step, part, part.Fields.First(f => f.Id == id));
                owner.Changed(this);
            }, "Which of these");
            form.Children.Add(choice);
            Add(picked, isOption: false, withLabel: false);
        }
        // A name of its own is only needed where the usual one says too little.
        var name = Fields.Text(Step.IsNamed ? Step.Name : "", _ => { }, "Name of the step", Step.Name);
        name.LostFocus += (_, _) => { if (name.Text != (Step.IsNamed ? Step.Name : "")) { editor.Rename(Step, name.Text); name.PlaceholderText = Step.Name; owner.Changed(this); } };
        if (showsOptions || Step.IsNamed) form.Children.Add(With("name", Fields.Labelled("What the step is called", name)));

        var used = editor.OptionsUsed(Step) + parts.Count(p => p.Group is null && IsExtra(p.Fields[0]) && !Step.Fields[p.Fields[0].Id].IsEmpty());
        var options = new HyperlinkButton { Content = showsOptions ? "Fewer details" : used > 0 ? $"More details, {used} in use" : "More details", Style = Paint.Style("LinkButton") };
        options.Click += (_, _) => { showsOptions = !showsOptions; Refresh(); };
        form.Children.Add(options);
        if (showsOptions) foreach (var option in owner.Books.Catalog?.Options ?? []) Add(option, isOption: true);
        if (editor.Undo(Step) is { } undo) form.Children.Add(new TextBlock { Text = undo, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None });
    }

    /// <summary>What most people leave alone comes with the details.</summary>
    private static bool IsExtra(StepField field) => field.Optional && field.Kind is ("text" or "toggle" or "command");

    private void Add(StepField field, bool isOption, bool withLabel = true)
    {
        var editor = owner.Editor;
        var box = Fields.For(field, BookEditor.Value(Step, field, isOption), value =>
        {
            // What is so anyway need not be written down.
            var isUsual = field.Default is not null && System.Text.Json.Nodes.JsonNode.DeepEquals(value, field.Default);
            var isOff = field.Kind == "toggle" && field.Default is null && !value.Flag();
            editor.Set(Step, field, isUsual || isOff ? null : value, isOption);
            owner.Changed(this);
        }, editor.Earlier(Step), owner.BringFile);
        var labelled = field.Kind == "toggle" || !withLabel ? box : Fields.Labelled(field.Title, box);
        if (!string.IsNullOrEmpty(field.About) && field.Kind != "toggle") labelled = new StackPanel { Spacing = 6, Children = { labelled, new TextBlock { Text = field.About, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None } } };
        form.Children.Add(With(field.Id, labelled));
    }

    private StackPanel With(string field, FrameworkElement item) => new() { Children = { item, (errors[field] = new FieldError()) } };

    /// <summary>Says what is wrong at its field; what has no field here is said below the step's name.</summary>
    public void Show(IReadOnlyList<Problem> problems)
    {
        foreach (var (field, error) in errors) error.Text = problems.FirstOrDefault(p => p.Field == field)?.Text;
        var first = problems.Count > 0 ? problems[0] : null;
        var isSaidHere = first is not null && (!IsOpen || !errors.ContainsKey(first.Field));
        summary.Text = isSaidHere ? first!.Text == "This is needed" ? "Something is missing here" : first.Text : owner.Editor.Summary(Step);
        summary.Style = Paint.Style(isSaidHere ? "ReadingAlarm" : "Reading");
        (summary.TextWrapping, summary.TextTrimming) = (TextWrapping.NoWrap, TextTrimming.CharacterEllipsis);
    }

    /// <summary>Opens the form where the problem is, also among the options.</summary>
    public void Reveal(Problem problem)
    {
        if (problem.Field == "name" || owner.Books.Catalog is { } catalog && (catalog.Options.Any(o => o.Id == problem.Field) || catalog.Kind(Step.Kind)?.Fields.Find(f => f.Id == problem.Field) is { } field && IsExtra(field))) showsOptions = true;
        IsOpen = true;
        StartBringIntoView(new BringIntoViewOptions { VerticalAlignmentRatio = 0.2 });
    }
}
