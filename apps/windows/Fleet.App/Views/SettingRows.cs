// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;

namespace Fleet.App.Views;

/// <summary>Settings below each other: what one is, a sentence about it, and at the end how to change it.</summary>
internal sealed partial class SettingRows : StackPanel, IDrawn
{
    private const double Widest = 720;

    /// <summary>With more rows above it, the first name of a section keeps its distance from them.</summary>
    public SettingRows(bool isFirst = true)
    {
        first = isFirst ? 10 : 28;
        if (isFirst) Margin = new Thickness(32, 8, 32, 28);
    }

    /// <summary>A page of its own, in the middle and never wider than one can read well.</summary>
    public ScrollViewer Page()
    {
        Grid.SetColumn(this, 1);
        return new ScrollViewer { Style = Paint.Style("PageScroller"), Content = new Grid { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = new GridLength(1000, GridUnitType.Star), MaxWidth = Widest + 40 }, new ColumnDefinition() }, Children = { this } } };
    }

    private readonly double first;

    public void Section(string title) => Children.Add(new TextBlock { Text = title, Style = Paint.Style("Section"), Margin = new Thickness(0, Children.All(c => c.Visibility == Visibility.Collapsed) ? first : 28, 0, 8) });

    public TextBlock Remark(string text)
    {
        var words = new TextBlock { Text = text, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None, Margin = new Thickness(0, 10, 0, 0) };
        Children.Add(words);
        return words;
    }

    /// <summary>Living is a line below that says something else from time to time.</summary>
    public Border Row(string title, string? about, FrameworkElement? control, FrameworkElement? living = null)
    {
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Margin = new Thickness(0, 8, 0, 9), Children = { new TextBlock { Text = title, Style = Paint.Style("RowName") } } };
        if (!string.IsNullOrEmpty(about)) words.Children.Add(new TextBlock { Text = about, Style = Paint.Style("Reading") });
        if (living is not null) words.Children.Add(living);
        var line = new Grid { ColumnSpacing = 24, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { words } };
        if (control is not null)
        {
            control.VerticalAlignment = VerticalAlignment.Center;
            Grid.SetColumn(control, 1);
            line.Children.Add(control);
        }
        var row = new Border { MinHeight = 52, BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 1, 0, 0), Child = line };
        Children.Add(row);
        return row;
    }

    /// <summary>Something over the whole width, at its right end.</summary>
    public void Foot(params IReadOnlyList<FrameworkElement> all)
    {
        var line = new StackPanel { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, Spacing = 10, Margin = new Thickness(0, 12, 0, 0) };
        foreach (var one in all) line.Children.Add(one);
        Children.Add(new Border { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 1, 0, 0), Margin = new Thickness(0, Children.LastOrDefault() is TextBlock ? 14 : 0, 0, 0), Child = line });
    }

    public static ToggleSwitch Toggle(string name, bool now, Action<bool> set)
    {
        var toggle = new ToggleSwitch { IsOn = now, OnContent = "", OffContent = "", MinWidth = 0, Margin = new Thickness(0, 0, -8, 0) };
        AutomationProperties.SetName(toggle, name);
        toggle.Toggled += (_, _) => set(toggle.IsOn);
        return toggle;
    }

    /// <summary>Buttons and words side by side.</summary>
    public static StackPanel Side(params IReadOnlyList<FrameworkElement?> all)
    {
        var line = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6 };
        foreach (var one in all)
        {
            if (one is null) continue;
            one.VerticalAlignment = VerticalAlignment.Center;
            line.Children.Add(one);
        }
        return line;
    }

    public void Redraw() { foreach (var row in Children.OfType<Border>()) row.BorderBrush = Paint.Brush("Line"); }
}

/// <summary>
/// One of the pages of the settings. It is made anew when it shows other things, and the focus of
/// the keyboard stays where it was. What a list or a menu has just changed is only filled in: when
/// what they belong to goes away while they close, Windows can end the app.
/// </summary>
internal abstract partial class SettingsPart : UserControl, IPlace
{
    private readonly string[] topics;
    private readonly ScrollViewer scroller;
    private string shown = "-";

    protected SettingsPart(params string[] topics)
    {
        this.topics = topics;
        Content = scroller = Rows.Page();
    }

    protected SettingRows Rows { get; } = new();
    protected MainWindow Main { get; } = MainWindow.Current;
    protected AppModel Model => Main.Model;
    protected FeatureModel Features => Main.Model.Features;
    protected bool IsConnected => Model.IsDemo || Model.Client is not null;

    public virtual void Come(object? what, bool isNew)
    {
        Features.PropertyChanged += Changed;
        Refresh();
    }

    public virtual void Leave() => Features.PropertyChanged -= Changed;
    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (topics.Contains(args.PropertyName)) Refresh(); }

    /// <summary>Which things the page shows, as a text: only when that is another one it is made anew.</summary>
    protected abstract string Print { get; }
    protected abstract void Make();
    /// <summary>Has everything say how it is now.</summary>
    protected virtual void Fill() { }

    protected void Refresh()
    {
        var now = Print;
        if (now != shown) { shown = now; Anew(); }
        Fill();
    }

    private void Anew()
    {
        var focused = XamlRoot is null ? null : FocusManager.GetFocusedElement(XamlRoot) as DependencyObject;
        var name = focused is Control control && Contains(focused) ? Called(control) : null;
        // What has the focus goes away. Until its successor is there the page itself has it, or it would go to the edge of the window.
        if (name is not null) { scroller.IsTabStop = true; scroller.Focus(FocusState.Programmatic); }
        var offset = scroller.VerticalOffset;
        Rows.Children.Clear();
        Make();
        if (offset > 0) { Rows.UpdateLayout(); scroller.ChangeView(null, offset, null, true); }
        if (name is null) return;
        Rows.UpdateLayout();
        if (name.Length > 0 && Find(Rows, name)?.Focus(FocusState.Programmatic) == true) scroller.IsTabStop = false;
    }

    private bool Contains(DependencyObject? item)
    {
        for (; item is not null; item = Microsoft.UI.Xaml.Media.VisualTreeHelper.GetParent(item)) if (ReferenceEquals(item, Rows)) return true;
        return false;
    }

    /// <summary>What a button says can change with what it did, so it can also have a name of its own as its tag.</summary>
    private static string Called(Control control) => control.Tag as string ?? AutomationProperties.GetName(control);

    private static Control? Find(DependencyObject item, string name)
    {
        if (item is Control { IsEnabled: true, IsTabStop: true } control && Called(control) == name) return control;
        for (var i = 0; i < Microsoft.UI.Xaml.Media.VisualTreeHelper.GetChildrenCount(item); i++) if (Find(Microsoft.UI.Xaml.Media.VisualTreeHelper.GetChild(item, i), name) is { } below) return below;
        return null;
    }

    private Task before = Task.CompletedTask;

    /// <summary>
    /// Changes something at once, with a question when the rules want one. One change after the
    /// other, as each says what was there before it. When it was not done, that is said and the
    /// page shows how it is.
    /// </summary>
    protected async void Change(string topic, Func<FleetClient, bool, Task> work)
    {
        var last = before;
        TaskCompletionSource mine = new();
        before = mine.Task;
        await last;
        try
        {
            await Main.Carry(work);
            await Features.Refresh([topic]);
        }
        catch (OperationCanceledException) { Fill(); }
        catch (Exception problem) { Model.Report(problem); Fill(); }
        finally { mine.SetResult(); }
    }
}
